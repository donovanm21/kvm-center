---
title: Troubleshooting
section: Reference
order: 80
---

# Troubleshooting

## Migrations

| Symptom | Fix |
|---------|-----|
| `No route to host` connecting to 16514 | Firewall. `firewall-cmd --permanent --add-port=16514/tcp --add-port=49152-49215/tcp && firewall-cmd --reload` on both source + dest. |
| `Connection refused` connecting to 16514 | Nothing listens on the destination. `systemctl status libvirtd-tls.socket virtproxyd-tls.socket` there: hosts that run `libvirtd` need the first one, hosts that run `virtqemud` (the default of RHEL 9, Rocky Linux 9 and Fedora) the second. The agent opens the right one within a minute, unless both are disabled; its log says so. |
| `authentication failed: Failed to verify peer's certificate` | Certs signed by different CAs (partial re-enrollment). Re-run `install-agent.sh --enroll-token` on both sides. |
| `Certificate owner does not match the hostname` | Connecting by IP/FQDN not in the cert's SAN list. Re-enroll with the FQDN you actually dial. |
| Ghost VM on source after live migration | Pre-v5.10.4 agent. Upgrade via `bootstrap.sh --update-agents`. |
| `dest open(...): Permission denied` on offline scp | Existing disk on target is `qemu:qemu 0600`. Fixed in v5.11.2 — upgrade. |
| Out-of-band `virsh migrate` refused by libvirtd | Expected — the qemu hook on dest requires an active server-issued grant. Use the kvm-center SPA or `kvmctl vm migrate`. |

## Enrollment

| Symptom | Fix |
|---------|-----|
| `enrollment token invalid or expired` | Tokens are one-time and live 10 min in memory. Mint a fresh one. |
| Hypervisor doesn't show the mTLS pill | Cert exists but `hypervisor_certs.<hostid>` Host ID doesn't match. Check that you enrolled with the FQDN that matches the `_id` in `db.hosts`. |
| Binary download fails from a hypervisor | v5.24+ serves binaries at `https://<server>:8190/downloads/*` — install snippets pass `curl -k` to tolerate the default self-signed cert. Make sure 8190/tcp is reachable from the hypervisor's management VLAN. |
| Agent log shows `telemetry: server returned 403` | The server couldn't match the report to an enrolled host. The message says why. Upgrade the agent, or re-run `install.sh` to enrol the host again. If agents connect through a proxy that terminates TLS, connect them directly instead. |
| System Health: `Changes are not being saved since …` | The server cannot write its data; the message says why. Everything goes on from memory, so **do not restart the server**: changes since then would be lost. Free space on the disk, or make it writable again. The next save, within 30 seconds, stores everything and the message goes away. If you must restart, first download a backup (Settings → Backup) and restore it afterwards. |
| System Health: `Agent reports without a valid enrolment certificate` | The agent is too old to send its certificate, or the certificate is missing, expired, revoked, or issued for a different host ID. Upgrade the agent first; if the message stays, re-enrol the host. |

## Auth

| Symptom | Fix |
|---------|-----|
| `invalid or expired token` on kvmctl | Token may be revoked or expired. `kvmctl logout` then re-login with a fresh token. Personal tokens default to 30 days. |
| Lost admin access | Use a system token with `admin` permission (still valid even if the admin password is lost). If none exists, start the server once with `-recovery-admin`, see [below](#resetting-a-forgotten-admin-password), or restore from backup. |

## Metrics

| Symptom | Fix |
|---------|-----|
| `replied 401` on Send test sample | Token doesn't belong to the bucket's org. Rebuild the Influx token with write access to the bucket. |
| No data in Grafana after enabling | Confirm Settings → Metrics shows a non-zero last-send count within 30 s. Verify bucket + measurement prefix match the dashboard variables. |
| `replied 400`, or `influx refused … samples, dropped` in the server log | Influx read the samples and does not accept them, for example because a field has another type in this bucket. They are dropped, and later ones are sent. Influx says in its own log what is wrong. |

## Commands

| Symptom | Fix |
|---------|-----|
| Action returns `failed` with `watchdog killed child: <action> did not complete within …` | `virsh` did not answer in time and was ended. Usually libvirtd hangs. libvirt may still finish the action, so check the VM before you try again. For a snapshot of a VM with much memory, allow more time: see [Operations → Watchdog](/docs/operations#watchdog). |
| Long action shows as `pending` in command-log for several minutes (v5.47.2+) | Expected. The server's POST /command timed out (or got a 5xx) so we don't yet know whether the agent finished. The reconciler polls each agent every 30 s and resolves the entry once the agent reports back. The deadline before pending → `unknown` is 30 minutes. |
| Same long action lands as `failed` in admin UI but the VM is in the expected state (pre-5.47.2) | Known bug pre-v5.47.2: HTTP timeouts to the agent locked in a `failed` verdict even when libvirt completed the action. Upgrade. |
| Pending command never resolves (v5.47.2+) | Check the agent is reachable on `:8081` from the server (`curl http://<host>:8081/health`). The reconciler logs `command-reconciler: poll …: <err>` every 30 s on connection failure. If the agent is reachable, the request_id may have aged out of its 35-min outcome cache — entry will flip to `unknown` after 30 min. |
| Admin UI shows `command.reconciled` audit events flooding | Symptom of an agent in a permanent error loop returning 5xx for every command. Check the agent log on the host. |
| `409 Conflict — another action is already in flight for this target` (v5.48.1+) | Expected; one of the operator's tabs already has a pending action on this VM. The response carries the `conflicting_request_id` — find it in the Recent Tasks pane. Cancel it first if you want to override. |

### Boot reconciliation (v5.48+)

When the agent restarts, any action that was in flight is in
ops.db with `state=running`. The agent resolves these on startup
by querying libvirt:

| Action | Resolution rule |
|---|---|
| START | `virsh domstate` running → success; else failed. |
| STOP / FORCESTOP | running → failed; stopped/missing → success. |
| DELETE_VM | VM missing → success; else unknown. |
| SNAPSHOT | snapshot present → success; else failed. |
| DELETE_SNAPSHOT | snapshot gone → success; else failed. |
| MIGRATE / OFFLINE_MIGRATE / EDIT_VM / CHANGE_MEDIA / REVERT_SNAPSHOT / POWER_CYCLE | unknown — manual review (libvirt's instantaneous state can't tell us whether the action applied). |

If the recorded `child_pid` is still alive in `/proc` at startup
(rare; usually the parent's `Pdeathsig` SIGKILL takes the child
with it), the row is marked `unknown` with the PID in the error
field. The action may complete on its own; the operator decides.

## Notifications

| Symptom | Fix |
|---------|-----|
| Discord rejects with 400 | Pre-v5.4.2 agent shipped raw event JSON. Upgrade — the auto-detect maps Discord URLs to the chat envelope. |
| Webhook never fires on migration | Pre-v5.4.3 pointer-aliasing bug — upgrade. Also check Settings → Notifications → event subscriptions include the relevant type. |

## Runbooks

### Patching a hypervisor — entering maintenance mode

Use maintenance mode whenever you're about to reboot, kernel-patch,
or hardware-touch a hypervisor. Workflow:

1. **Hosts → click the host → Maintenance**. Optional: tick
   *Drain VMs* to live-migrate every running guest off before
   the host enters maintenance.
2. The host reports `maintenance=true` to the placement gate. New
   VM creation targeting it is refused, and any `MIGRATE` whose
   destination is the host is refused. Migrations *off* the host
   are still allowed — that's the point of draining.
3. Watch the Migrations view. Drain runs sequentially (one VM at
   a time) so the existing concurrent-migration gate stays clean;
   each VM picks the least-loaded online host as its target.
4. Once the host is empty / patched / rebooted, **Maintenance →
   Exit**. The host returns to the placement pool on its next
   telemetry tick (≤ 30 s). If a drain is still running, it ends
   after the VM that is moving; the others stay.

What if a drain VM has no eligible target? It's skipped (the
audit row says `skipped: no eligible target`) and the drain
continues to the next VM. Non-draining patches still work — exit
maintenance after the reboot and the host catches back up.

### Hypervisor agent offline

The dashboard marks a host **OFFLINE** after 2 minutes without a
report. Effects:

- Inventory data goes stale but is preserved — VM rows linger so
  the operator still sees what *was* there.
- Commands targeting the host (start, stop, snapshot, console)
  fail with *agent unreachable*.
- A running migration from this host stays *running*, because the copy
  may go on without the agent. The server keeps asking, and ends the
  record when the VM is reported by the destination or the agent answers;
  after 90 minutes without an answer it is *failed*.

Recovery checklist:

1. SSH to the hypervisor, `systemctl status kvm-center-agent`. If
   the unit is running, the issue is network — confirm
   `curl -k https://<server>:8190/health` responds.
2. If the unit is stopped, `tail -n 100 /var/log/kvm-center-agent.log`
   usually names the cause (cert expired, libvirtd offline,
   binary segv).
3. **Cert expired** is by far the most common: re-run the install
   one-liner with a fresh enrollment token from Settings → TLS →
   Hypervisor PKI. The new cert replaces the old in place; the
   agent restarts cleanly.

Hosts that sent no report for 30 days are removed from the inventory,
with their VMs. To change that time, send
`{"phantom_host_prune_after_days": 90}` (1–365) as an administrator to
`POST /api/settings/update`. The audit
log has an entry `host.pruned` for each of them. The host comes back with its next report.

### Resetting a forgotten admin password

Three escape hatches in priority order:

1. **API token** — with a token whose owner has `admin`, and that has
   no scopes or the scope `admin`:

   ```sh
   S=https://<server>:8190; H="Authorization: Bearer $TOKEN"
   curl -k -H "$H" $S/api/users      # shows the id of each user
   curl -k -X PUT -H "$H" -H 'content-type: application/json' \
     -d '{"password":"<new password>"}' $S/api/users/<id>
   ```

   If the authenticator is lost too, add `"totp_enabled":false`.
2. **`-recovery-admin`** — start the server once with this flag, or
   with `KVM_CENTER_RECOVERY_ADMIN=1` in its environment (with Docker
   Compose: in `.env`, then `docker compose up -d`). The account
   `admin` gets a new random password, the Administrator role and no
   second factor; it is created if there is none. The password is in
   the server's log, on the line that starts with `recovery-admin:`.
   Sign in, change it, and remove the setting: each start with it
   sets a new password. The change is in the audit log.
3. **Restore from backup** — last resort if you don't have a
   system token *and* can't restart the server with new flags.
   See `backup.md` for the import path; the restored snapshot
   carries the admin user's old password hash so you'd need a
   backup taken when the password was known.

## Database

| Symptom | Fix |
|---------|-----|
| `mongo connection refused` at boot | The `kvm-center-mongo` container exited or didn't reach Ready. `docker compose logs kvm-center-mongo` — disk-full and OOM are the usual suspects. |
| `mongo exit 14` after a fresh install | Disk pressure on the docker host. Free space before the next start. |
| Slow startup, telemetry stalls | Mongo working-set is too big for available RAM. Default deploys are sized for ~50 hosts; bump container memory or migrate to a dedicated DB host. |
