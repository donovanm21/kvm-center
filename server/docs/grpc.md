---
title: Agent gRPC channel
section: Reference
order: 85
---

# Agent gRPC channel (v5.27)

kvm-center's control plane serves a gRPC endpoint alongside the HTTP
REST API. The two transports are complementary:

- **HTTP REST** stays authoritative for telemetry ingest, setup,
  inventory CRUD, everything the SPA consumes, and everything
  `kvmctl` drives. Synchronous request/response over TLS on `:8190`.
- **gRPC** covers signals that only make sense as streams — long-
  running migrations where the operator wants real-time progress,
  future live VM metrics, and future console session lifecycle.

gRPC uses the same port as the API, 8190, and the same certificate. For
a port of its own, start the server with `KVM_CENTER_GRPC_ADDR=:8095`,
and set `KVM_CENTER_GRPC_ADDR=<server>:8095` for the agents.

## Schema

Source of truth: [`proto/agent.proto`](https://github.com/donovanm21/kvm-center/blob/main/proto/agent.proto).
Generated Go code is committed at `gen/agentpb/` so nobody has to
run `protoc` to build from source.

```proto
service AgentService {
  rpc StreamMigrationProgress(stream MigrationProgress) returns (Ack);
  rpc StreamVMMetrics(stream VMMetricSample) returns (Ack);
  rpc OpenConsoleSession(ConsoleRequest) returns (ConsoleResponse);
}
```

## StreamMigrationProgress (v5.27.0 — implemented)

The source-side agent opens one stream per in-flight migration and
pushes `MigrationProgress` frames as `virsh migrate --verbose` reports
percentage. The control plane updates the matching `MigrationRecord`
in real time, so the Migrations page can show per-stage progress
instead of waiting for the sync HTTP response.

Benefits observed in the v5.25.1 stuck-migration incident: had this
stream been wired, the operator would have seen progress frames
continuing after the server restart window and wouldn't have needed
to stop the VM or manually reconcile the Mongo record.

Caveats the boot reconciler still covers:

- If the gRPC frame arrives AFTER the server has restarted and
  reloaded from Mongo, the record may be missing a `running` entry
  yet — the frame is dropped with a log line, and the reconciler
  finalises the record once telemetry confirms the VM's location.
- A terminal frame (`phase="complete"` or `phase="failed"`) fans out
  through `finalizeMigration`, same as the synchronous HTTP reply.
  Double-finalisation is safe: the second call is a no-op.

## StreamVMMetrics

Agents stream CPU and memory samples for their running VMs. Samples for
another host's VMs are ignored and reported in `Ack.last_error`.

## OpenConsoleSession

Issues a short-lived console token. Only a host that presents its enrolment
certificate gets one, and only for its own VMs. Users open consoles through
the web UI, which checks their `vm.console` permission.

## Security

Agents present the certificate they received at enrolment. The server accepts
only the certificate currently on record for the host: a revoked or replaced
one is refused, and revoking it also ends streams that are already open.

Agents that predate certificates may name their host in the
`x-kvmc-agent-host` metadata instead, if `grpc_require_client_cert` is off. It
is on by default for new installations. The name alone is refused for a host
that has reported with its certificate since the server started.

## Auditing

gRPC RPCs don't yet append to the `audit_events` ring. Migration
outcomes are still audited via the existing HTTP command path. When
more services move to gRPC, they'll gain audit coverage in a
dedicated interceptor (one entry per terminal RPC, not per frame).
