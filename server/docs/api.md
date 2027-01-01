---
title: API reference
section: Reference
order: 70
---

# API reference

Every UI action has a corresponding HTTP endpoint. This page is
hand-maintained — an auto-generated reference is on the roadmap.
All endpoints except the ones explicitly noted require
authentication (session cookie or `Authorization: Bearer kvmc_…`).

## Conventions

- Base URL: `https://<server>:8190`
- JSON in, JSON out. Content-Type: `application/json`.
- Errors: `{"error": "message"}` with an HTTP 4xx/5xx status.
- All state-changing endpoints write an audit event.

## Inventory

### `GET /api/hosts`
Returns the known hypervisors with telemetry and PKI state.

### `GET /api/hosts/<id>`
Single host detail.

### `GET /api/vms?host=<id>&search=<q>`
All VMs, optionally filtered by host or a free-text substring.

### `GET /api/storage?host=<id>`
Storage pools — capacity, allocation, available, state, path, type.
Telemetry-backed; refreshes per-tick.

## Commands

### `POST /api/command`
The unified command path. Body:

```json
{
  "host_id": "hv01.example.com",
  "vm_uuid": "…",
  "vm_name": "web01",
  "action": "START",
  "params": { "destination": "10.0.0.12" }
}
```

Actions: `START`, `STOP`, `RESTART`, `FORCESTOP`, `POWER_CYCLE`, `SNAPSHOT`,
`REVERT_SNAPSHOT`, `DELETE_SNAPSHOT`, `MIGRATE`, `OFFLINE_MIGRATE`,
`DELETE_VM`.

`START` also continues a paused VM, for example one that libvirt paused
because its storage was full.

For `START`, `POWER_CYCLE` and `REVERT_SNAPSHOT`, send the verified
`vm_uuid`. If you send only `vm_name`, the server must find a unique UUID
for that name on the selected host. It sends both identifiers to the
agent. If the name is unresolved or another host lists the same UUID,
the server returns HTTP 409. Verify ownership and refresh inventory
before submitting a new request with a new request ID. A retry of a
pending name-only command returns HTTP 202 while its outcome is unknown.

`DELETE_VM` retains all disk images and attached media. Omit `delete_disks`
(or set it to `"false"`) to force off and undefine the domain, including NVRAM,
managed-save state, and snapshot metadata. `delete_disks="true"` is rejected
before any VM changes because exclusive storage ownership cannot currently be
verified. Review references, snapshots, and shared-storage dependencies before
cleaning up retained files separately. Any other nonempty `delete_disks` value
is rejected as invalid.

`MIGRATE` / `OFFLINE_MIGRATE` honour optional params:

- `migration_transport`: `"tls"` / `"ssh"` / empty (auto)
- `target_pool`: destination storage pool for offline (default: "default")
- `new_vm_name`: rename on destination (offline only)
- `regenerate_mac`: `"true"` to emit fresh 52:54:00 MACs
- `keep_raw`: `"true"` to round-trip raw → qcow2 → raw
- `discard_snapshots`: `"true"` to migrate offline although the VM's snapshots are lost
- `copy_storage`: `"true"` to include disks in live migrations

### Agent endpoints (internal)

These endpoints live on the agent's command port (`:8081`). Operators
do not normally call them directly — they exist for the server's
control loop. They need the server's signature (see Deployment), so a
plain `curl` gets `401`; `/health` is open, and `/migrate-status` answers
programs on the host itself.

#### `GET /command-outcome?request_id=<id>` (v5.47.2+)

Read-only lookup against the agent's outcome cache. Used by the
server's reconciler when an initial `POST /command` response was
lost (transport error, timeout, or 5xx). The cache holds the agent's
reply for 35 minutes; pre-5.47.2 agents do not implement this path
and return 404.

```json
GET /command-outcome?request_id=req_abc123
200 OK
{
  "request_id": "req_abc123",
  "outcome": "success",
  "status_code": 200,
  "message": "VM started",
  "cached_at": "2026-04-30T22:45:01Z"
}
```

`outcome` is `"success"` for 2xx, `"failed"` for 4xx, `"unknown"`
for unexpected codes. On `failed`, `error` carries the agent's
error string (extracted from the cached body's `error` or `message`
field). `cached_at` is when the agent finished the action and stored
its reply.

`404` is returned when the `request_id` is not in cache (never
reached the agent, or the agent restarted, or the 35-minute window
elapsed). The reconciler treats 404 as "no opinion, keep waiting"
until its own deadline expires.

### `GET /api/admin/command-log/evidence?request_id=<id>`

Requires `user.manage`. Looks up one retained task and asks its recorded host
for the same request ID. Returns `request_id`, `host_id`, `checked_at` (UTC
lookup time), and the agent's `outcome` (running, success, failed or unknown).
The server's task and reconciliation schedule stay unchanged. A missing task
returns 404, a missing host 503 and an unavailable or mismatched reply 502.

When available, `dispatch` reports whether the worker returned and whether
cancellation was requested. The count of unresolved admissions and the
closure and drain flags describe the target at lookup time. They can change
after the task ends. An absent report gives no evidence of completion.
Even a drained report covers only synchronous power commands on that agent.
Verify the VM identity, native work and other writers independently before
cleanup or retry.

### `GET /api/tasks/recent?limit=N` (v5.48.1+)

Newest-first list of recent tasks. RBAC: admins see all rows;
non-admins see rows where `actor_id` matches their user ID.

Use `host_id` to match the recorded host or `vm_uuid` to follow a VM across
hosts and renames. Add `request_id` to find a specific visible task, including
one outside the latest page. Request IDs are case sensitive. A missing or
inaccessible task returns an empty list. A VM search excludes records without
a UUID. Host IDs match exactly and UUIDs ignore case. The filters can be
combined. Supply each filter at most once with a nonempty value. The limit applies after filtering
and defaults to 20 (maximum 200).

```json
200 OK
{ "entries": [ { "request_id": "...", "action": "...", "outcome": "pending", "last_progress": { "progress_pct": 42 }, ... } ], "count": 8 }
```

### `GET /api/tasks?since=<unix>` (v5.48.1+)

Incremental tasks since the given epoch second. Used by the SPA
on tab-focus / reconnect.

### `GET /api/tasks/<request_id>` (v5.48.1+)

Single-row detail. 404 when unknown; 403 when the actor doesn't
own the row and lacks `user.manage`.

### `GET /api/tasks/stats?since=<unix>` (v5.48.1+)

Aggregates for the Dashboard fleet-activity widget. Default
window is the last 24 hours.

```json
{
  "since": 1717100000,
  "running": 2,
  "by_outcome": { "success": 14, "failed": 1, "pending": 2 },
  "by_action": [
    { "action": "MIGRATE", "count": 3, "avg_ms": 124000 },
    { "action": "DELETE_SNAPSHOT", "count": 5, "avg_ms": 9200 }
  ],
  "hourly": { "1717100000": 0, "1717103600": 2, ... },
  "now": 1717186400
}
```

### Async dispatch (v5.48+)

The agent can opt into returning **202 Accepted** for slow actions
when `KVM_AGENT_ASYNC_COMMANDS=true` in its environment. Response:

```json
202 Accepted
{
  "request_id": "req_abc123",
  "status": "running",
  "async": "true"
}
```

The action runs in a goroutine on the agent; the server's
reconciler polls `/command-outcome` to recover the terminal state.
Eligible actions: `DELETE_SNAPSHOT`, `OFFLINE_MIGRATE`, `DELETE_VM`,
`POWER_CYCLE`. Live `MIGRATE` is intentionally synchronous-only
until its migration-record lifecycle is async-aware too.

The 202 path requires ops.db (v5.48+); on agents where ops.db
failed to open, the agent falls back to the synchronous v5.47.2
behaviour automatically.

### `409 Conflict` on `/api/command` (v5.48.1+)

When an action is already in flight on the target VM, the
server refuses a second mutating call:

```json
POST /api/command  {"vm_uuid": "...", "action": "STOP", ...}
409 Conflict
{
  "error": "another action is already in flight for this target",
  "conflicting_request_id": "req_abc",
  "conflicting_action": "MIGRATE",
  "submitted_at": "..."
}
```

The SPA disables conflicting buttons + links to the in-flight
task in the Recent Tasks pane. An idempotent retry with the same
`request_id` short-circuits to the cached outcome (v5.32.17
behaviour) and does NOT trigger 409.

### `POST /api/command/cancel?request_id=<id>` (v5.48+)

Cancel a running command. Body (optional): `{"reason": "..."}`
becomes the cancel reason in audit + ops.db. Requires
`vm.lifecycle`.

```json
POST /api/command/cancel?request_id=req_abc
{"reason": "convergence stalled"}

200 OK
{"request_id": "req_abc", "state": "cancelled", "reason": "convergence stalled"}
```

The server proxies to the owning agent's `/command/cancel`. For
`MIGRATE` the agent invokes `virsh domjobabort`. A command that is one
running `virsh` gets SIGTERM and after 5 s SIGKILL. Nothing stops the
others (`POWER_CYCLE`, `DELETE_VM`, `DELETE_SNAPSHOT`), and the request
is refused. To cancel an `OFFLINE_MIGRATE`, use
`POST /api/migrations/cancel`.

An answer with status 202 and `cancellation_requested` means that the
command has been told to stop. Its outcome follows, and can still be
`success`.

Idempotent: a cancel against an already-terminal row returns
200 with the existing state.

### `POST /api/agent/command-progress` (v5.48.1+, internal)

Agents POST `CommandProgressFrame` payloads while a long-running
action is in flight. Server persists `last_progress` on the
command_log entry + emits `command_progress` SSE event.

```json
POST /api/agent/command-progress
{
  "request_id": "req_abc",
  "host_id":    "hv01",
  "action":     "DELETE_SNAPSHOT",
  "vm_name":    "web01",
  "phase":      "commit",
  "progress_pct": 42,
  "detail":     "qemu-img commit running"
}

200 OK
{"ok": true}
```

`progress_pct` is clamped to `[0, 100]`. Frames for unknown or
already-terminal `request_id`s are accepted but dropped (idempotent
"agent ahead of server" tolerance).

### SSE event `command_progress` (v5.48.1+)

Fired on every accepted progress frame. Payload mirrors the POST
body; clients use it to render real-time progress bars in the
Recent Tasks pane. High-frequency by design — frames are throttled
agent-side to every few seconds.

### SSE event `command` (v5.47.2+)

The server's live command reconciler emits this event whenever it
resolves a pending command-log entry to a terminal state. Clients
subscribed to `/api/events` (the existing SSE stream) receive:

```json
{
  "type": "command",
  "payload": {
    "request_id": "req_abc123",
    "outcome": "success",
    "host_id": "hv01",
    "action": "DELETE_SNAPSHOT"
  }
}
```

Use it to refresh the command-log page or per-VM badges without
re-polling. Per-poll attempts (404, network errors) are *not*
emitted — the event fires only on terminal transitions.

## Migrations

### `GET /api/migrations`
Newest-first list of running, completed, failed migrations.

### `POST /api/migrations/cancel?id=<id>`
Graceful abort. Requires `vm.migrate`.

### `GET /api/migrate-status?host=<id>`
Live progress from the current source agent.

## Snapshots

### `GET /api/vms/snapshots?host=<id>&vm=<name>`
Proxies the agent's `/snapshots/<vm>` endpoint.

## Hypervisor PKI (v5.10+)

### `POST /api/ca/enroll`
Admin-only. Body: `{"host_id": "hv01.example.com"}`. Returns a
one-time enrollment token (10-min TTL).

### `POST /api/ca/sign`
Public — gated by a valid enrollment token. Body:
`{"enroll_token": "enroll_…", "csr": "-----BEGIN CERTIFICATE REQUEST-----\n…"}`.
Returns the signed leaf + CA bundle.

### `GET /api/ca/bundle`
CA public certificate (PEM).

### `GET /api/ca/crl.pem`
Public. Revocation list of the cluster CA (PEM), `204` while nothing
was revoked. Agents install it as `/etc/pki/CA/cacrl.pem`.

### `GET /api/ca/hypervisors`
List issued certs with revocation state.

### `POST /api/ca/hypervisors/<host>/revoke`
Mark a cert revoked. Body: `{"reason": "…"}`. The server refuses the
host's reports, and the other hypervisors its connections within about
a minute. Connections that it has open are closed. A migration over SSH
between other hosts that runs at that moment fails, and its VM stays where
it was. Enrol the host again to undo it; that always needs the approval
of an administrator. Retiring a host revokes its
certificate too.

### `POST /api/admin/agent-secret/rotate`
Requires `user.manage`. Replaces the shared secret that signs commands
and console tokens. Returns `409` with `uncertified_hosts` if any host
hasn't reported with its certificate since the server started; those
hosts would stop accepting commands. `?force=1` rotates anyway.

## Grants (v5.11+)

### `GET /api/migrations/grant-pubkey`
Public. Returns the Ed25519 signer's public key as hex.

## Alarm history

`GET /api/alarms/episodes?scope=fleet` returns the active and most recent
ended occurrences. Use `host_id` or `vm_uuid` instead of `scope` to limit
the response to one object. Reads require `alarm.view`.

`POST /api/alarms/episodes?host_id=<id>&acknowledge=<occurrence-id>` records
the caller on one active occurrence. For a VM replace `host_id` with
`vm_uuid`. Requires both `alarm.view` and `alarm.acknowledge`. A stale or
already acknowledged occurrence returns 409. A fleet POST is invalid.
Existing user managers and their `user.manage` tokens retain access.

## Tokens

### `GET /api/tokens` / `POST /api/tokens`
Admin only — system tokens.

### `GET /api/tokens/me` / `POST /api/tokens/me`
Any signed-in user — their own tokens.

### `DELETE /api/tokens/<id>` (admin) / `DELETE /api/tokens/me/<id>` (self)
Revoke.

## Audit

### `GET /api/audit?action=<a>&actor=<a>&resource=<r>&since=<unix>&until=<unix>&success=true|false&limit=100&offset=0`
Requires `audit.view`. Returns retained events newest first. To investigate a
task, pass its URL-encoded `request_id` once with a nonempty value. Matching
is case sensitive and happens before pagination. It includes events with
that ID in `detail.request_id` and manual resolutions with the resource
`request/<id>`. Retries can produce multiple events for the same request.

A filtered reply echoes `request_id` alongside `events`, `total`, `offset`
and `limit`. Older servers can ignore this filter. Check the echoed ID
before displaying the results. An event can record a pending command or
an accepted cancellation request. Read the task for its current outcome.

## User management

All require `user.manage` (admin role by default).

### `GET /api/users`
List every account. Returns sanitised user records (no password
hashes, no TOTP secrets).

### `POST /api/users`
Create a new local user. Body: `{"username", "email", "password",
"role_ids": ["role_admin"], "enabled": true}`.

### `PUT /api/users/<id>`
Change what the body names and keep the rest: `email`, `enabled`,
`role_ids`, `group_ids`, `password` (a new one, without knowing the old
one), `totp_enabled` (only `false`, for a lost device). The last enabled
admin cannot be disabled or lose the role: `400`. The change is audited
as the acting user, not the target.

### `DELETE /api/users/<id>`
Delete a user. The last enabled admin cannot be deleted: `403`.

## Group + role management

### `GET/POST /api/groups`, `PUT/DELETE /api/groups/<id>`
Members inherit the roles assigned to a local group. LDAP sign-in
does not import directory groups or update local membership.

### `GET/PUT /api/groups/<id>/members`
`GET` lists the current users. `PUT` replaces the **entire** membership
with the user IDs in `user_ids`. To add one user, read the current list
and include the IDs of everyone who should remain. Sending
`{"user_ids":[]}` removes every member. The response lists the IDs
added and removed.

### `GET/POST /api/roles`, `PUT/DELETE /api/roles/<id>`
A role is a name + a list of permission strings (`vm.console`,
`host.manage`, etc.). The built-in roles (`role_admin`,
`role_operator`, `role_viewer`) are read-only.

`GET /api/roles` answers `{"roles": […], "permissions": […]}`; the second
list holds every permission string the server knows.

## Settings

- `GET /api/settings` + `POST /api/settings/update` — feature switches and
  general settings. An update changes what it names and keeps the rest.
- `GET/PUT /api/settings/notifications` + `POST /api/settings/notifications/test`
- `GET/PUT /api/settings/metrics` + `POST /api/settings/metrics/test`
- `GET/PUT /api/settings/audit-shipping` + `POST /api/settings/audit-shipping/test`.
  Stored secrets read as `(configured)`. Leave them out or send them like that
  to keep them, send `""` to remove them. For another server they have to be
  entered again.
- `GET /api/settings/database` — backend kind (mongo / json), address,
  whether it answers, last change, size in bytes
- `POST /api/settings/database/test` — connects to the MongoDB named in the
  body: `{"url": "mongodb://…", "db": "kvm-center"}`
- `POST /api/settings/database/migrate` — writes a copy of the current data to
  another backend: `{"to": "mongo", "url": "…", "db": "…"}` or
  `{"to": "json", "path": "…"}`. The running server keeps the one it has.

## TLS management

- `GET /api/tls/status`
- `POST /api/tls/upload`
- `POST /api/tls/regenerate`
- `GET /api/tls/cert.pem`

## Docs

- `GET /api/docs/tree` — list all pages (slug, title, section, order)
- `GET /api/docs/page/<slug>` — rendered HTML + TOC

## First-boot setup wizard (v5.20+)

- `GET /api/setup/state` — **public**. Returns `{complete, completed_at,
  has_any_host}`. The SPA reads this before login so it can redirect
  an admin into the wizard on a fresh install. No secrets in the
  response.
- `POST /api/setup/complete` — admin (`user.manage`). Marks the
  wizard finished so the SPA stops redirecting. Backfilled to
  `complete=true` at boot on any upgrade path that already has an
  admin user, so existing installs never see the wizard.

## Versioning + health

- `GET /api/version` — `{"version": "vX.Y.Z"}`. Public.
- `POST /api/client-error` — any signed-in user. The web UI reports a page that stopped rendering; the server writes it to its log as one line that starts with `web UI error:`.
- `GET /health` — `{"status": "ok", "overall": "green", "version": "…"}`. Public. Answers 503 with `"status": "down"` only when the database cannot be reached. `overall` is the state of the whole system: it is `red` when, for example, a hypervisor is offline.
- `GET /downloads/*` — agent / kvm-tools / kvmctl binaries + install scripts (unauthenticated; enrollment token is the real gate on cluster access).
