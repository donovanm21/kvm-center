---
title: Notifications
section: Operations
order: 65
---

# Notifications

kvm-center fans operator-relevant events out to one or more sinks. A
**channel** is a delivery target; a **subscription** picks the event
types that get routed to a channel. Channels and subscriptions live
under **Settings → Notifications**; nothing is enabled by default.

## Review a resource alarm

Open **Fleet Alarms** in the sidebar to search by alarm, target, VM UUID
or operator. Filter by status and severity. Select an alarm name to inspect
that occurrence on the host or VM. Back restores the filters and page.
Objects outside your visible inventory have no link. If the occurrence
expires, the link cannot acknowledge a replacement.

With `alarm.view`, you can read all fleet alarms, including target identities
and operator names. To acknowledge an occurrence, you also need
`alarm.acknowledge`. You can work directly in **Fleet Alarms** without inventory
access. With the corresponding inventory permissions you can also open a
host or VM and select **Alarms**. Host history includes storage pools.
VM history follows the recorded UUID across hosts. A replacement VM starts a
new alarm period even if it reuses the old name.

Existing user managers retain access. Reading or changing alarm definitions
still requires `user.manage`. See [Authentication](/docs/authentication) for
token scope and rollback guidance.

Choose **Needs acknowledgment** to see alarms awaiting attention.
**Acknowledge** records who took responsibility for that occurrence and when.
It leaves the alarm active and does not silence notifications. The action is
logged as `alarms.acknowledge` in the audit log. A later occurrence needs its
own acknowledgment.

The evaluator runs every 30 seconds. A paused evaluation retains the last
known alarm. Only a measured return to normal shows as **Recovered**. A rule
or target change can end an alarm without confirming recovery. Choose
**Ended** to review these outcomes alongside the original trigger.

The server keeps active alarms and the latest 500 ended occurrences across
all objects in memory. This history and acknowledgment state reset on server
restart or restore. The audit log follows its own retention policy.

## What fires a notification

Triggers are baked into the server — operators choose which to act
on, not whether they fire. The current set:

| Event type                   | Fires when |
|------------------------------|------------|
| `vm.crashed`                 | Telemetry transitions a VM into crashed/shutoff. |
| `vm.recovered`               | A previously-crashed VM transitions back to running. |
| `host.offline`               | A host stops sending telemetry past the freshness window. |
| `host.recovered`             | The host comes back online. |
| `migration.complete`         | A live or offline migration finalises successfully. |
| `migration.failed`           | A migration record terminates with status=failed. |
| `tls.expiring`               | Server TLS cert expires within the warning window. |
| `ca.expiring`                | Cluster CA cert expires within the warning window. |
| `hypervisor.cert.expiring`   | A leaf hypervisor cert expires within the warning window. |
| `command.failed`             | A task that somebody started (Recent Tasks) fails. |
| `command.cancelled`          | Such a task is cancelled. |
| `command.unknown`            | The server cannot find out how such a task ended. |
| `ca.enrolment.request`       | A hypervisor waits for approval in Settings → TLS. |
| `alarm.fired`, `alarm.cleared` | A resource alarm is raised or ends. |
| `snapshot.policy.failed`     | A snapshot policy cannot create or delete a snapshot of a VM. Sent once per VM, until the policy has worked for it again. |

The full list (including any added in newer releases) is exposed in
the UI's "Default event subscriptions" panel.

## Channels

Three kinds, configured per-channel:

### Webhook

A POST to a URL with one of three payload shapes — auto-detected
by hostname, or pinned via the *Payload format* selector:

- **Discord** — rich embed with severity-coloured left bar and
  inline fields. Auto-selected when the URL host contains
  `discord`.
- **Slack** — `attachments` envelope with the same colour + field
  treatment. Auto-selected when the URL host contains `slack`.
- **Generic** — raw event JSON. Useful for n8n / Zapier / any
  custom listener.

Optional **HMAC secret**: if set, kvm-center signs the body with
HMAC-SHA256 and ships the digest in the `X-KVMCenter-Signature`
header. Recipients can verify integrity + origin.

Enter the final address. A redirect that would drop the content
(301, 302, 303) is an error, not a delivery.

### Email

SMTP delivery. Per-channel `to` + `from` overrides; falls back to
the global SMTP defaults (host, port, user, password) if left
blank. On port 465 the connection uses TLS from the start; on any
other port STARTTLS is used when the server offers it. An e-mail
that is not accepted within 30 seconds fails, and the channel shows
the error.

### Discord Gateway *(v5.52.0+)*

Routes notifications through a paired **Discord Gateway**
companion service — a fan-in proxy that owns the persistent
websocket to Discord and lets multiple sources (kvm-center +
alertmanager + grafana + ad-hoc JSON) share a single audit
channel without each holding its own bot token. Pairing
exchanges credentials programmatically; there's no token to
copy or webhook URL to invent.

In **Settings → Notifications**, configure the gateway in the
**Discord Gateway** panel (toggle on, enter host + port, save,
approve in the gateway's UI), then add a `+ Add Discord Gateway
channel` from the channels list above to pick which event types
fan into the audit channel.

Full operator reference — pairing protocol, state machine, TLS
posture, security model, troubleshooting — lives in the
dedicated [Discord Gateway](/docs/discord-gateway) page.

## Per-channel subscriptions

By default, every channel inherits the global *Default event
subscriptions* set (the checkboxes at the top of the
Notifications tab). Override per-channel by ticking *Override
defaults* on the channel and choosing the events.

Use case: route `migration.failed` to a PagerDuty webhook and the
chatty `vm.crashed` stream to a quieter Discord channel.
