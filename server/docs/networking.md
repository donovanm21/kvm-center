---
title: Networking & firewall
section: Operations
order: 65
---

# Networking & firewall

Everything kvm-center does is HTTP(S) or libvirt-over-TLS. This
page lists every port it listens on or dials, and what to budget
for bandwidth during migrations.

## Listening ports

### Control plane (server host)

| Port  | Protocol | Consumer             | Scope            | Notes |
|-------|----------|----------------------|------------------|-------|
| 8190  | HTTPS    | Operators + agents + kvmctl + kvm-tools | LAN / trusted | Primary (and only) endpoint since v5.32.5. UI, API, `/downloads/*`, agent telemetry, gRPC multiplex — all terminate here. Install scripts use `curl -k` to tolerate the default self-signed cert; trust is tightened once an operator-provided cert is installed. Terminate behind a reverse proxy for WAN exposure. |
| 8090  | HTTP     | off by default | — | Plain-HTTP fallback for guest tools older than v5.32. `KVM_CENTER_LEGACY_HTTP=1` turns it on; with Docker, also map the port. |

### Hypervisors

| Port         | Protocol     | Who dials it           | Notes |
|--------------|--------------|------------------------|-------|
| 8081         | HTTP         | Control plane, other hypervisors | Commands. Every request is signed, but not encrypted: keep it inside the management network. |
| 16514        | TCP (TLS)    | Other hypervisors      | libvirt mTLS control (migrations). |
| 49152-49215  | TCP          | Other hypervisors      | Memory and copied disks of live migrations, encrypted when both hosts have a certificate for it. |
| 5900-59xx    | TCP          | Control plane (VNC proxy) | Per-VM VNC sockets, usually bound to localhost — kvm-center proxies them over 8081 so you don't expose them. |

### Guests (kvm-tools)

Outbound only. Guests post telemetry to the control plane on port
**8190** (TLS). v5.32.4+ kvm-tools auto-migrates any legacy `:8090`
config in its own systemd unit on the first boot after self-update.
The server's `:8090` listener was retired in v5.32.5 — fleet is
fully TLS. Nothing listens inside the guest.

## Firewall recipe

`install-agent.sh` (v5.10.8+) opens the hypervisor-side ports via
firewalld automatically. For iptables / nftables-only deployments:

```sh
# hypervisor
firewall-cmd --permanent --add-port=8081/tcp
firewall-cmd --permanent --add-port=16514/tcp
firewall-cmd --permanent --add-port=49152-49215/tcp
firewall-cmd --reload

# control plane
firewall-cmd --permanent --add-port=8190/tcp
firewall-cmd --reload
```

Traffic directions to permit between nodes:

- **Control plane → hypervisors**: 8081/tcp.
- **Hypervisors → control plane**: 8190/tcp (telemetry + CA enrol +
  `/downloads/*` binary pulls for `update-agent.sh`, all over TLS).
- **Hypervisor ↔ hypervisor**: 8081/tcp, 16514/tcp and
  49152-49215/tcp; 22/tcp for migrations with the SSH transport.
  East-west only — never exposed beyond the management VLAN.
- **Operators → control plane**: 8190/tcp. If users hit the UI via
  a reverse proxy, that's the only inbound port the server needs.

## Bandwidth considerations

### Live migration

Live migration streams guest RAM + dirty pages until the VM
converges. Budget on the migration data range (49152-49215/tcp):

| Guest RAM | Idle guest | Write-heavy guest |
|-----------|------------|-------------------|
| 2 GB      | ~20 s @ 1 Gbps | ~45 s, converges |
| 8 GB      | ~75 s @ 1 Gbps | may stall w/o 10 GbE |
| 32 GB     | ~5 min @ 1 Gbps | plan for 10 GbE |

**1 GbE is the practical floor** for live migration. Anything
larger than 16 GB RAM or actively writing to memory wants 10 GbE
between hypervisors or it will fail to converge and fall back to
paused-page-copy, which looks like a long hang to the guest.

Set `copy_storage=true` only when the destination doesn't share the
source's storage pool — it doubles the data transferred (disk +
RAM). A 50 GB qcow2 on 1 GbE is ~7 minutes by itself.

### Offline migration

Offline copies the whole disk. No RAM transfer, so throughput is
the bottleneck and there's no convergence problem.

- **mTLS path** (v5.11.6+, default): `virsh vol-upload` over
  qemu+tls://. Streams the raw disk — budget `disk_size /
  link_speed`. A 50 GB disk on 1 GbE is ~7 minutes; on 10 GbE,
  ~45 seconds.
- **SSH path** (legacy fallback): scp over OpenSSH. Slightly slower
  due to double-encryption (SSH + any qcow2 compression). Same
  order of magnitude.

### Telemetry + metrics

Negligible. Each agent posts a ~5 KB JSON payload every 15 s
(~350 B/s steady-state per hypervisor). InfluxDB line-protocol
writes from the server are similar. None of this shows up on a
bandwidth graph.

## Latency

Migrations tolerate up to ~5 ms RTT comfortably, ~20 ms with
longer convergence windows. The control plane → agent channel is
request/response and doesn't care about latency beyond "does the
browser feel laggy."

Cross-site migration works but is not recommended unless both
sites share an L2 stretched network for the guest's bridge —
libvirt does not retag VLANs for you, and the guest's MAC + IP
follow it across.

## Hardening checklist

- Expose **8190** to operators and agents — it's the single port
  everything speaks. `:8090` was retired in v5.32.5; nothing listens
  on it by default.
- Put the server behind a reverse proxy if operators come in over
  WAN. HSTS + a real cert beats the self-signed bundle.
- Lock 16514 + the QEMU range to the hypervisor subnet.
- Guests never need inbound rules for kvm-tools.
- If the key of the cluster CA may be known to somebody else: stop the
  server, move the files `ca.crt` and `ca.key` out of its `ca/`
  directory, and start it. It makes a new CA. Then run `install.sh` on
  every hypervisor again to enrol it. Until then, the host is offline
  in the UI; its VMs keep running.
