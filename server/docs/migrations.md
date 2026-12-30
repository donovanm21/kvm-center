---
title: Migrations
section: Reference
order: 50
---

# Migrations

kvm-center supports live and offline migration between any two
enrolled hypervisors. Live migrations stream the running VM
from one QEMU to the other (see [Encryption](#encryption-of-live-migrations)); offline migrations ship a compressed disk, then define the
VM on the target.

An offline migration keeps the VM's state. A running VM is shut down,
moved and started on the target. If its system has not shut down after
two minutes, the power is cut; the result of the migration says so. A
VM that was shut off stays off: it is started paused for a moment to
prove that the target can run it, which does not run the guest. The
source disks are deleted only after that. A VM in another state, for
example paused, is refused.

If the target is lost just after it started the VM, nobody can tell
whether the VM runs there. KVM Center then tries for two minutes to
remove it there, and otherwise leaves it shut off on the source host. The
error of the migration says so. Look at the target, and remove the VM
there before you start it on the source host. This is also so when you
cancel the migration at that moment.

While a VM is being migrated, KVM Center refuses every other action for
it, on both hosts. Wait for the end, or cancel the migration. Scheduled
snapshots skip the VM. If somebody starts the VM on the source host or
changes its disk with another tool during an offline migration, the
migration fails, the copy is deleted and the VM stays on the source host.

Before the VM is stopped, the agent checks that it can be moved:

- every disk is an image file. LVM volumes and network disks are not
  copied. Migrate such a VM live; the target needs a volume with the
  same path;
- the VM has no devices of the host (PCI or USB passthrough). On the
  target it would take whatever has the same address there, which can be
  the target's own network card. Remove them with `virsh edit` first;
- no other VM on the source host uses the disks, for example as the base
  of a linked clone, because they are deleted there at the end;
- the target has no other VM with the same name.

It also refuses what it would lose:

- snapshots, because they are inside the disk file and are not
  converted. The Migrate modal warns about them and then goes on;
  `kvmctl` needs `--discard-snapshots`, the API
  `discard_snapshots=true`. An offline drain leaves such VMs on their
  host;
- a virtual TPM, whose keys cannot be sent to another host. Migrate
  such a VM live;
- the memory of a VM that libvirt has saved (`virsh managedsave`, or the
  `libvirt-guests` service when the host was restarted). Such a VM is shown
  as shut off. Start it, then migrate it.

Both kinds of migration refuse a target that still has the VM, switched
off, with saved memory from when it ran there before. The next start
there would continue the old memory on the newer disks. If the VM on the
source is the current one, remove the old memory with the command in the
error message.

An ISO in a CD drive is not copied. If the target has no file with the
same path, the drive is empty there.

UEFI variables (boot entries, Secure Boot keys) are copied into the
storage pool of the disks. The autostart setting is kept, also by a
live migration.

After a live migration that copied the storage, the old disk files stay
on the source host. Delete them there when you no longer need them.

A live migration leaves disks where they are if both hosts use the same
folder, for example on NFS, whether or not **Copy storage** is ticked.
The agent finds out by creating a small file in the storage pool of the
destination.

The same holds for block devices, such as a LUN of a SAN or a logical
volume on one. Here the agent compares the ID that libvirt reads from the
device on each host, so both hosts need a storage pool with the device.
Without one, a live migration with **Copy storage** is refused.

An offline migration never replaces files on the target. If a disk name
is taken, the new disk gets a number, such as `web-vda-2.qcow2`. A live
migration cannot rename disks. It is refused if a VM on the target uses
a file with the same path. A file that no VM there uses, such as an old
copy of the disk, **is overwritten**.

An offline migration deletes the disks on the source only after the
target has written its copies to its storage. A power cut on the target
no longer loses the VM. Over mTLS the agent on the target confirms this,
so upgrade the agents of both hosts: with an older one on the target the
migration is refused before the VM is shut down. If the target restarts
during the migration, the migration fails and the VM stays on the source.

An offline migration from the UI, with the progress bar running:

![Offline migration from the Actions menu](/api/docs/media/03-live-migration.webp)

## Transports

| Transport | When used | How the bytes move |
|-----------|-----------|--------------------|
| **mTLS** | Both source + dest have an active cluster-CA cert | Live: `virsh migrate qemu+tls://<dest>/system`. Offline: `virsh -c qemu+tls://<dest>/system vol-upload`. |
| **SSH** (legacy) | Either side isn't enrolled yet, or operator pinned it | Live: `qemu+ssh://kvm-migrator@<dest>/system` via the shared keypair. Offline: `scp` + `virsh define` via the same user. |

The Migrate modal surfaces a Transport toggle (**Auto / mTLS
(Recommended) / SSH (Legacy)**). Auto picks mTLS when both hosts are
ready. The migration record's **Transport** column reflects what
actually ran.

## Encryption of live migrations

The transport protects the connection between the libvirt daemons and
decides which host may migrate to which. The memory of the VM, and its
disks if they are copied, travel beside it on the ports 49152–49215. QEMU
encrypts them, and checks the other side, when both hosts have a
certificate for it.

The agents fetch these certificates from the server by themselves and
renew them. They are in `/etc/pki/qemu`, valid for 90 days, and come from
a CA that is used for nothing else, because QEMU can read the key. Nothing
has to be set up or restarted. Until both hosts have one, for example
while an agent is not upgraded, a live migration is **not encrypted**. The
result of the migration and **System Health** say so.

The agent changes nothing if `/etc/pki/qemu` holds certificates from
somewhere else, or if libvirt is told to use others
(`/etc/pki/libvirt-migrate`, or `default_tls_x509_cert_dir` and
`migrate_tls_x509_cert_dir` in `qemu.conf`). To do without encryption, set
`KVM_CENTER_MIGRATION_TLS=0` in `/etc/kvm-center/agent.env` and restart
the agent.

Offline migrations send the disks over the transport itself, which is
always encrypted.

## Grants (v5.11+)

Every mTLS migration carries an Ed25519-signed grant bound to
`{src, dst, vm_uuid, 5-min TTL}`. Flow:

1. Server mints + records the grant (`migration.grant.issue` audit).
2. Source agent forwards it to the destination's `/prepare-grant`
   before any libvirt call.
3. Destination validates offline against the cached server pub key,
   checks binding + TTL, records single-use in a durable log.
4. `/etc/libvirt/hooks/qemu` dials the local agent during "prepare
   begin"; no cached grant ⇒ libvirtd refuses the migration.

This prevents an operator running `virsh migrate` by hand on a
hypervisor from bypassing kvm-center's authorization layer.

## Advanced offline options

Offline-only, under the Migrate modal's **Advanced** section. They need
the mTLS transport and a disk that ends up as qcow2; otherwise the
migration is refused:

- **Target storage pool** — pick from pools discovered via telemetry
  on the destination. Defaults to "default" if present, else the
  first running pool. Used for `virsh vol-create-as` + `vol-upload`.
- **Rename VM on destination** — rewrites `<name>` in the domain
  XML. UUID preserved so per-VM state (notes, guest-telemetry
  cache, console secret) follows the migration.
- **Regenerate MAC addresses** — emits fresh 52:54:00-prefixed
  locally-administered MACs per interface. Use when cloning so the
  source VM keeps its network identity.

Live migrations don't expose these — live assumes identical config
on both sides.

## SSH-transport host-key checking (v5.44.0)

The agents report the SSH host keys of their hosts, and every agent
fetches the whole list from the server once a minute into
`/var/lib/kvm-migrator/.ssh/known_hosts`. Live and offline migrations over
SSH check the destination against it, and refuse one with another key
("Host key verification failed"). Don't edit that file: it is overwritten.
To add keys of your own, send them to the server with
`PUT /api/admin/ssh-known-hosts` and `{"content": "<lines of known_hosts>"}`.

A destination that is not in the list, for example because its agent is
too old to report its keys, is accepted the first time and remembered in
`/root/.ssh/known_hosts`. **Settings → General → Strict SSH host-key
checking** turns that off, so that only the list counts.

After new SSH host keys were made on a host, restart its agent: it reads
them when it starts.

The keys with which the hosts sign in to each other spread the same way.
SSH migrations with a new host work about two minutes after it is
enrolled.

The setting threads through `Features.SSHStrictHostKeyChecking` →
`/api/command` params (`strict_host_key=yes`) → agent's
`setSSHStrict` → `ssh -o StrictHostKeyChecking=…`.

Audit events for SSH migrations have carried the chosen transport
since v5.37.1, so the trail still distinguishes legacy SSH dials
from the strict ones.

## Concurrency

The server refuses overlapping migrations on the same source or
destination host with a 409 response. Live migrations are
synchronous on the agent; offline runs async and the server polls
`/migrate-status` every second.

## Cancellation

The Migrations view's Cancel button issues a graceful abort:

- Live: `virsh domjobabort <vm>` on the source, where the VM goes on
  running.
- Offline: the agent honours a context cancel at every step and
  rolls back (deletes transferred disks, restarts the source VM if
  we'd already shut it down).

The migration is shown as running until the agent reports its end. If
the request came too late, it is completed all the same. An agent that
cannot cancel, or does not know how to cancel a live migration, says so;
update such an agent.

## Troubleshooting

See [Troubleshooting → Migrations](/docs/troubleshooting#migrations)
for the common failure modes and their fixes.
