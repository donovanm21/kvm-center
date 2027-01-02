---
title: Backup and restore
section: Operations
order: 68
---

# Backup and restore

kvm-center ships a built-in backup for the control plane's state.
Physical VMs on the hypervisors are **not** affected by backup or
restore — those are handled by your libvirt / storage backup strategy.

## What's in a backup

A kvm-center backup tarball contains:

| File | Contents |
|------|----------|
| `manifest.json` | Version, timestamp, operator identity, schema format, bytes |
| `store.json` | The full `persistData` snapshot — users, groups, roles, API tokens, hosts, VM inventory, snapshot policies, audit events, features, notifications config, metrics config, hypervisor certs, console secret, command history, gateway pairing, retired hosts and pending enrolments |
| `tls/server.crt`, `tls/server.key` | Configured HTTPS certificate and key |
| `ca/*` | Cluster CA, grant signer and secret-box material |

Not included (out-of-band — back up separately):

- `.env` (contains `KVM_MONGO_PASSWORD`)
- MongoDB data volume (alternative to `store.json` for same-version restore)

## Take a backup

### From the API

`POST /api/admin/backup` (requires `user.manage`) streams a `tar.gz`:

```sh
umask 077   # the file holds the CA key and password hashes
curl -fsSLOJ \
  -H "Authorization: Bearer $KVMCTL_TOKEN" \
  -k https://kvm-center.example.com:8190/api/admin/backup
```

The response is saved as `kvm-center-backup-YYYYMMDD-HHMMSS.tar.gz`.

### From the docker host

The API export includes configured TLS and CA files and fails if
configured material cannot be read. For an additional disaster-recovery
copy, pair it with a filesystem copy of the server's data volume:

```sh
# as root on the docker host, after: read -rs KVMCTL_TOKEN
(
  set -e
  umask 077          # only you may read the copies
  d=$(mktemp -d)
  # 1. API export (catches the full store snapshot)
  curl -fsSLk -o "$d/store.tar.gz" \
    -H "Authorization: Bearer $KVMCTL_TOKEN" \
    https://localhost:8190/api/admin/backup
  # 2. TLS + CA material (on-disk)
  docker cp kvm-center-server:/var/lib/kvm-center/tls  "$d/tls"
  docker cp kvm-center-server:/var/lib/kvm-center/ca   "$d/ca"
  # 3. .env (contains KVM_MONGO_PASSWORD — keep safe)
  cp /opt/kvm-center/.env "$d/env"
  tar czf ~/kvmc-dr-$(date +%Y%m%d).tar.gz -C "$d" .
  rm -rf "$d"
)
```

## Restore

Online restore is temporarily disabled. `POST /api/admin/restore`
returns **503** without reading the upload or changing live files.
A safe replacement must restore the active backend and security files
transactionally, with live writers stopped. The current API does not
provide a validation-only or dry-run mode.

### Offline recovery

Plan and rehearse recovery on an isolated deployment first. Preserve a
separate, verified copy of the existing database and security volumes
before replacing anything. Use a backup from a trusted source and verify
all manifest checksums and TLS/CA material before copying files.

The steps below apply only to a deployment using the **JSON backend**.
For MongoDB, see the backend-specific requirements below; copying
`data.json` does not replace an existing Mongo database.

1. Stop the stack: `docker compose -f /opt/kvm-center/docker-compose.yml stop kvm-center-server`
2. If the backup is encrypted (`.enc`), [decrypt it](#encrypted-backups).
   Extract the backup tarball and inspect `manifest.json` to confirm
   the version matches (major/minor at minimum).
3. Copy `store.json` into the server's data volume:
   ```
   docker run --rm -v kvm-center_kvm-center-data:/target \
     -v "$PWD:/src" alpine \
     cp /src/store.json /target/data.json
   ```
   (If the compose project has another name, look the volume up with
   `docker volume ls`.)
4. If restoring TLS + CA material, copy `ca/` to `/target/ca` in the same
   volume, and the files of `tls/` into the volume
   `kvm-center_kvm-center-tls`.
5. Restart: `docker compose -f /opt/kvm-center/docker-compose.yml start kvm-center-server`
6. Confirm: `/api/version` returns, login works, the Hosts page
   shows the expected inventory.

## Mongo notes

When MongoDB is configured, it is the authoritative persistent store.
The API backup serializes the in-memory state loaded from that backend,
including storage-only credential fields, but restoring `data.json`
alone does **not** replace a populated Mongo database. It is not a live
parallel cache.

Automatic import of a plain JSON file requires an empty database, even
when no hosts are registered. Startup leaves the file in place if the
database contains records. An explicit overlay restore still requires a
fresh destination. Keep other writers stopped throughout the import.

For the default data path, a successful import archives the source as
`data.json.migrated`. Preserve any earlier archive separately before a
new import. The server records MongoDB in `data.json.backend` before
clearing the import marker. If startup reports missing MongoDB configuration,
restore the connection settings for the verified destination before restarting.

A remaining `data.json.importing` marker stops startup.
Preserve the source, archive and destination for diagnosis. After a
partial write, restore the pre-import volume and retry against a fresh
database. If the import completed, verify the destination and archived
source before removing a leftover marker.

Use a tested MongoDB-native restore plan, or import the snapshot into a
separate fresh recovery database and verify it before changing the server's
configuration. Keep the original database intact until recovery is
validated. The legacy bootstrap restore helper does not provide an atomic
Mongo restore and must not be treated as a one-step recovery workflow.

For a Mongo-level point-in-time backup (e.g. against a
filesystem-corruption scenario), use mongodump:

```sh
docker compose -f /opt/kvm-center/docker-compose.yml exec kvm-center-mongo sh -c '
  mongodump -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" \
    --authenticationDatabase admin --db kvm-center \
    --archive=/tmp/kvmc.archive --gzip'
docker compose -f /opt/kvm-center/docker-compose.yml cp \
  kvm-center-mongo:/tmp/kvmc.archive ./kvmc-mongo-$(date +%Y%m%d).archive
chmod 600 ./kvmc-mongo-*.archive
```

Pair with the `/api/admin/backup` export and you cover both the
"app state corrupt" and "DB-volume corrupt" scenarios.

## Safety during active migrations

Both scheduled and ad-hoc backups serialize the in-memory store
under a read lock — they are safe to run concurrently with a
migration. The migration's progress frames update the
MigrationRecord under a write lock that blocks the export
momentarily; the export resumes once the writer releases. Worst
case: the export takes a few seconds longer than usual.

Online restore remains disabled even when no migrations are running.
Offline recovery requires stopping the service and accounting for any
in-flight hypervisor operations before replacing control-plane state.

## Rollback

Use the verified database and security-volume copies taken before recovery.
Do not assume a migration artefact such as `data.json.migrated` contains
the latest state. Validate login, pairing, inventory and command history in
an isolated recovery deployment before resuming normal operations.

## Scheduling

**Settings → Backup → Schedule** (v5.43.0+). Tick the **Enable**
checkbox, set how often, pick a destination path, and choose how many
tarballs to keep (`retain_count`). *How often* is a number of hours
(`every_hours`) or a cron expression with five fields (`cron_expr`).
**Cron expressions are in UTC**; the page shows the last and the next
run in the time zone of your browser. The first backup runs within a
minute of saving a new schedule.

Tarballs are written atomically and rotation drops the oldest beyond
`retain_count`. The scheduler writes to a directory in the container.
Pick a path in a mounted volume, or better one that is mounted from
another machine: the default `/var/lib/kvm-center/backups` is in the
same volume as the data.

When a backup fails, the page and **System Health** show the error, and
the server tries again after an hour, or at the next scheduled time if
that is earlier.

### Encrypted backups

With a passphrase, tarballs are encrypted (`…tar.gz.enc`). The server
stores the passphrase with its data, so keep a copy somewhere else:
without it, the backups cannot be opened.

`kvmctl` opens an encrypted backup on any machine, without a server:

```sh
kvmctl backup decrypt kvm-center-backup-20260101-030000.tar.gz.enc
```

It asks for the passphrase, or takes it from `KVMCTL_BACKUP_PASSPHRASE`,
and writes the `.tar.gz` next to it (`--out` for another place). That
file holds private keys: delete it after use. Try this once before you
rely on it.
