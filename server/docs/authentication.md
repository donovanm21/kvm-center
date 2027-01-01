---
title: Authentication
section: Reference
order: 40
---

# Authentication

kvm-center supports two primary authentication mechanisms, both
homed against the same user + RBAC store.

## Browser sessions

The SPA uses cookie-backed sessions. Login flows:

- **Local password** — username + password against the built-in
  user store. TOTP (RFC 6238) second factor available per-user.
- **External IdP** — OIDC (generic + Google + GitHub + Microsoft
  presets), SAML 2.0, LDAP/AD. First-time IdP login creates a user
  with the IdP's default role; subsequent logins match by
  `(provider_id, subject)`.

A first sign-in is linked to the local account with the same email
address, if there is one. For OAuth2 / OIDC this needs an address the
provider confirms with `email_verified: true` (github.com addresses
count as confirmed). Otherwise the sign-in is refused when a local
account has that address. If your provider doesn't send the claim and
you control every account there, turn on **Trust email addresses from
this provider** in Settings → Providers. For Microsoft, first replace
`common` in the issuer URL with your tenant ID.

SAML needs to know this server's own address, to tell sign-ins meant
for it from those meant for another service of the same identity
provider. Set the **Public URL** in Settings → General (or
`KVM_CENTER_PUBLIC_URL`) to the address the identity provider has on
record, or enter an **SP entity ID** in the provider's settings.
Without either, SAML sign-in is refused.

Users can start at the login page or at the identity provider. An
answer from the identity provider signs in once. A sign-in that began at
the login page has to be finished within an hour, and has to be started
again if the server was restarted in the meantime.

Session cookies are `HttpOnly`, `SameSite=Strict`, scoped to `/`.
A session ends after 7 days without activity. The store prunes
expired sessions every 10 minutes. An account can have 100 sessions:
one more sign-in ends its longest unused one, first of the same
program. Scripts should use an API token instead of signing in.

When an administrator sets a new password for a user or disables the
account, the user's sessions end. API tokens keep working after a new
password; revoke them in Settings → API Tokens if they may be known to
someone else.

## LDAP sign-in and local groups

The provider's **User filter** controls who can sign in through LDAP.
For example, a filter that requires membership in a directory group
does not grant that group's members any KVM Center roles. Assign roles
to the user or add them to local groups after their first sign-in.

Removing someone from the required directory group blocks their next
LDAP sign-in once the directory reflects the change. It leaves active sessions
and local grants in place. To end sessions immediately, disable the user
in KVM Center. Review their direct roles and local group memberships
before restoring access.

## API tokens

For scripting (`kvmctl`, CI, Ansible, etc.) mint a bearer token.
Two tiers:

| Kind | Who | Default expiry | Managed at |
|------|-----|----------------|------------|
| **User** | Any signed-in user, for themselves | 30 days | User menu → My API tokens |
| **System** | Admins only, for service accounts | No expiry | Settings → API Tokens |

Both inherit the owner's permissions by default. Wire format:

```
Authorization: Bearer kvmc_<id>.<secret>
```

The secret is shown **once** at creation and persisted as SHA-256
only. Lose it, mint a new one.

An account can have 100 user tokens. At the limit its revoked and
expired ones are removed from the list to make room; the audit log
keeps their history.

### Token scopes (v5.51+)

A token can optionally carry an explicit list of permission strings —
its **scopes** — that *narrows* what it can do below the owner's
effective permissions. Scopes are an *additional* gate, never an
elevation:

- **No scopes set** (legacy) — token can do anything the owner can do.
- **Scopes set** — request needs the perm in **both** the owner's
  effective set **and** the token's scope list. A token whose owner
  has `admin` but whose scope is `["vm.view"]` can *only* read VMs.
  A `["host.manage"]` scope on a non-admin owner without `host.manage`
  still 403s.

The wildcard `admin` in a scope list means "every perm the owner
holds" — use it on full-access tokens you don't want to enumerate,
not as a way to escalate.

A token with scopes (other than `admin`) can't manage its owner's
account: listing, creating or revoking the owner's tokens and changing
the second factor answer 403. With `user.manage` it can create system
tokens, but only with scopes it has itself.

Pick scopes when minting:

- **Web UI** — Settings → API Tokens, or User menu → My API tokens.
  The "Scopes" check-list is optional; leave empty to inherit.
- **API** — `POST /api/tokens` or `/api/tokens/me` with a `"scopes":
  ["vm.view", "vm.lifecycle"]` field. Unknown perm strings 400.

The audit event records `detail.token_scopes=<csv>` on every
scoped-token action so a post-incident review can see at a glance
whether a token was full-access or narrowed.

### Audit attribution

Every action taken via a token records `detail.via=token:<id>` on
the audit event. The Audit Log's **Via** column distinguishes:

- **CLI · <token-id>** — a bearer token
- **WebUI** — a browser session
- **System** — background tasks (snapshot scheduler, drain,
  migration poller)

Filtering the audit log by action + outcome, then scanning the Via
column:

![Audit log filter and inspect](/api/docs/media/06-audit-log.webp)

## RBAC

Every API endpoint is gated on a permission string. Permissions are
enforced by the server — the SPA just uses them to grey out buttons.

### Permission reference

| Permission | Grants |
|------------|--------|
| `admin` | Wildcard — implies every other permission, including ones added in future releases. Use sparingly. |
| `vm.view` | Read the VM inventory, per-VM detail pages, and telemetry. |
| `vm.lifecycle` | Start / stop / reboot / force-off a running VM. |
| `vm.create` | Provision new VMs through the Create VM wizard. |
| `vm.delete` | Undefine (permanently destroy) a VM domain and its disks. |
| `vm.migrate` | Live or offline-migrate a VM between hypervisors. |
| `vm.snapshot` | Create, revert, and delete libvirt domain snapshots + manage snapshot policies. |
| `vm.console` | Open the VNC console and view per-VM screenshots / thumbnails. |
| `vm.edit` | Edit VM notes and hardware (CPU / RAM / NICs). |
| `host.view` | Read the hypervisor inventory and per-host detail pages. |
| `host.manage` | Toggle maintenance mode, re-enrol, or remove a hypervisor. Draining its VMs also needs `vm.migrate`. |
| `storage.view` | Browse storage pools and the per-pool file list. |
| `storage.upload` | Upload ISOs and disk images into a pool. |
| `storage.delete` | Delete files from a pool through the UI. |
| `user.manage` | Create / update / disable users, groups, and custom roles. |
| `tls.manage` | Upload / regenerate / download the server TLS cert and the cluster CA material. |
| `alarm.view` | Read fleet and object alarm history, including target identities and acknowledgment names. |
| `alarm.acknowledge` | Acknowledge a specific alarm occurrence. Also requires `alarm.view`. |
| `audit.view` | Read the audit log (Settings → Audit). |

For a read-only duty desk, create a custom role with `alarm.view`. Add
`alarm.acknowledge` for responders. Add `host.view` or `vm.view` only if
the user also needs the corresponding inventory links. Alarm history covers
the whole fleet even without inventory access. Existing `user.manage` access
includes both alarm permissions. The built-in Operator and Viewer roles
receive neither by default.

An alarm-only API token for a responder needs both alarm scopes. Before
minting tokens with either new scope, verify that the recovery server
understands them. Older builds with strict scope validation reject stored
tokens with unfamiliar scopes, even after revocation. Keep a verified
pre-upgrade backup and use a compatible recovery build. Never strip scopes
to make a token load, as an unscoped token inherits its owner's permissions.

### Built-in roles

| Role | Permissions |
|------|-------------|
| **Administrator** | `admin` (wildcard) |
| **Operator** | `vm.view`, `vm.lifecycle`, `vm.create`, `vm.delete`, `vm.migrate`, `vm.snapshot`, `vm.console`, `vm.edit`, `host.view`, `storage.view`, `storage.upload`, `storage.delete` |
| **Viewer** | `vm.view`, `host.view`, `storage.view` |

Built-in roles are managed — they can't be deleted or edited. The
Operator role covers every VM and storage action a day-to-day
operator needs; platform-admin permissions (`host.manage`,
`user.manage`, `tls.manage`, `audit.view`) intentionally stay on
the Administrator role only.

Custom roles: Settings → Roles → **New role** — pick any subset of
the permissions above and assign to users or groups.

## VM console access

Launching the VNC console is the most sensitive day-to-day
permission — an operator with `vm.console` can read the screen,
send keystrokes, and move the mouse on a running guest. It is
protected by a **defence-in-depth stack**, not a single gate.

### Five layers of control

1. **Authentication.** The console HTML page (`/api/console/<host>/<vm>`)
   and the WebSocket upgrade (`/api/console-ws/<host>/<vm>`) both
   sit behind the same session middleware as the rest of the API.
   No cookie / no API token → 401. Sharing a console URL with
   someone who isn't signed in grants them nothing.
2. **RBAC.** Both endpoints are wrapped in `requirePerm("vm.console")`.
   Built-in Operator and Administrator roles include it; Viewer
   does not. Custom roles can grant or withhold it independently.
3. **Feature flag.** Settings → General → **Remote console** toggles
   `disable_console`. When off, the HTML page, the WebSocket
   upgrade, the `/api/vms/console-token` mint, and the per-VM
   screenshot endpoint all return 403 with a clear error. A user
   carrying `vm.console` can't deep-link past it.
4. **HMAC-signed short-lived tokens.** Before every WebSocket
   splice the server mints a 5-minute HMAC token bound to
   `{host, vm, exp, nonce}`. The agent re-validates the signature
   before it upgrades the socket to VNC. Rationale: pre-v5.0.2 the
   agent served `/console/<vm>` and `/ws/<vm>` with no auth —
   anyone on the management network who could type a URL had full
   console access. The HMAC plugs that hole even if an agent is
   accidentally exposed beyond the control plane's subnet.
5. **Audit trail.** Every opened console connection writes a
   `vm.console` audit event with the acting user, VM name, and host
   ID, also when a script opens it without the page. A token from
   `/api/vms/console-token` is recorded with `route: agent`. Admins can
   review at **Settings → Audit** or ship the stream to an external
   aggregator via Settings → Audit shipping.

An open console is checked again every few seconds. It closes when the
user signs out, is disabled or loses `vm.console`, when the API token is
revoked or expires, or when remote consoles are turned off. This does not
reach a console that was opened at the agent's own port with a token from
`/api/vms/console-token`: the web UI does not use that way, and it needs
access to the management network.

### Networking posture

The WebSocket is proxied server-side; the agent's VNC-proxy port
(default `:8081`) **never needs to be exposed to the browser**.
All console traffic rides the HTTPS channel on `:8190` along with
the session cookie. Firewall `:8081` down to the control plane's
subnet; browsers stay on `:8190`.

### Recommendations for high-trust environments

- Require **TOTP (2FA)** on accounts holding `vm.console` — the
  user menu shows a per-account toggle.
- Don't bake `vm.console` into a shared "everyone" role. Use the
  Operator role for VM custodians only; create a read-only role
  without it for auditors.
- Install an **operator-provided TLS cert** so the session cookie
  isn't tunnelled through a self-signed warning dismissed out of
  habit. See Settings → TLS.
- When a laptop is lost, set a new password for its user in
  Settings → Users. That ends their sessions; a long-lived cookie is
  the highest-impact credential exposure console access implies.

## TOTP (2FA)

User menu → Security & 2FA → Start setup. A QR code + manual-entry
key appear; scan with any RFC 6238 authenticator. Enter a
verification code to enable. Every sign-in with a password then
requires the code too, for local accounts and for LDAP/AD accounts.
A code works for one sign-in. A sign-in through OIDC or SAML does not
ask for it: use the second factor of that provider.

An administrator can turn it off for somebody who lost the device:
Settings → Users → Edit.

## Examples

### curl with a token

```sh
# Bearer token format: kvmc_<8-char id>.<40-char secret> — paste the real
# value from Settings -> API Tokens.
curl -H "Authorization: Bearer kvmc_YOUR_TOKEN_HERE" \
     https://kvm.example.com:8190/api/hosts
```

### kvmctl login

```sh
kvmctl login --server https://kvm.example.com:8190 --token $TOKEN
kvmctl whoami
```
