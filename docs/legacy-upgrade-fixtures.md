# Saved-source synthetic upgrade gate

`internal/legacyfixture` pins data declarations to saved source `c018b31b74d7d75ed8c49921dc0812bf5999d81f`. `source.json` records exact file hashes. This is source provenance, not a claim that a deployed artifact was built from it.

The versioned `synthetic-saved-c018b31-bson-v1` fixture covers the 29 legacy Mongo collections plus an unknown collection. It includes declared nested entities, canonical/default BSON spellings, cross-references, jobs, expired sessions, mixed timestamp representations, all three legacy history tiers and an unknown tier, binary/decimal/numeric unknown data, and index/TTL metadata. All values are synthetic. Job configuration and TTL metadata are inert; no legacy worker or index is activated.

Acceptance has distinct outcomes:

* **Offline preservation accepted:** all original BSON/index bytes remain unchanged through conversion, verified raw-history reading, restoration from the preservation bundle and reconversion. Retained checksums are emitted as synthetic evidence. The converter continues to report `activation=false`.
* **Full legacy runtime refused:** the actual current binary receives a separate normalized copy in a fresh owned Mongo database with only `_id_` indexes. It must exit on legacy history before starting the application. Every collection/document/index and the original source must remain unchanged. Refusal is not a successful upgrade.
* **Current public runtime accepted separately:** existing history/artifact lifecycle checks cover current-format boot/read/write/restart, backup restoration and rollback to the pinned pre-history public artifact. They do not establish compatibility with the saved legacy schema or deployment.
* **Legacy rollback unproven:** no verified deployment-matched server artifact and complete restore record are supplied. Never substitute a version string, source hash, agent binary, or old application backup for that evidence.

Known unsupported semantics include alarms/affinity, legacy tag representation, tiered floating-point history, Host.AgentTLSPort, VM.HasPassthrough and guest Arch/GrowResult. Unknown fields are retained as raw BSON; typed decoding may discard them and is not accepted as active compatibility. Exact-source history stores independent five-minute/hour/day observations with sample counts and floating averages/maxima, not the public fixed-point bounded representation.

The saved legacy application's ExportSnapshot omits alarms, affinity rules, history, VM tags, command log, Discord gateway, removed hosts and pending enrollments. Its application backup is therefore insufficient for full-schema rollback. Any future rollback must restore a verified raw snapshot and required companions into a fresh destination and use a pinned original artifact; candidate writes remain separate. No expiry, archive pruning, live conversion, deployment, host action or release publishing is authorized by these tests.

## Exact deployed-source profile

`GenerateDeployed` separately pins `synthetic-deployed-6db8c723-bson-v1` to source `6db8c7237bd7cf507532391c0dc0c2e36a70f696` (v5.61.58). `deployed-source.json` records hashes for model, store, history, Mongo backend and persistence declarations. Comparing these sources with saved `c018b31` identifies the later persisted `vm_tags` addition and API-only VM.Tags (`bson:"-"`). The shared persisted fields and history declarations are unchanged. This profile generates the deployed 28 collections plus the unknown refusal collection; the saved-source profile remains 29 plus unknown.

Both profiles independently run byte-preservation, raw-history reading, restoration/reconversion and actual-binary refusal checks. The deployed profile never generates the later tag collection; no source snapshot is edited or removed to force boot, and populated legacy history and unsupported fields still require refusal. Evidence carries each profile's source/schema separately. This establishes source-shaped refusal, not successful active migration or artifact identity. Neither profile starts legacy jobs or activates TTL.

## Active host/VM component compatibility

The current Mongo writer now prepares both host and VM replacement sets before writing either. For retained identities, it preserves undeclared root fields as exact BSON values. Nested containers containing undeclared fields retain their original bytes only while their typed projection is unchanged; changing or removing such a container refuses. Duplicate/conflicting identities, ambiguous case spellings, alias conflicts and lossy BSON type conversions refuse. Known field edits remain writable; this is not a read-only adapter. Obsolete records still follow explicit snapshot deletion semantics; immutable offline originals remain the recovery authority.

This is a single-application-writer contract, consistent with the existing snapshot backend. It is not a transaction or compare-and-swap against external Mongo clients. An error during database writes can still leave a partial snapshot and requires full retry. The preflight tests specifically prove that compatibility refusal in either entity plan occurs before host/VM replacement or deletion. They do not claim cross-collection atomicity.

`TestHistoryAcceptanceEntityOpaqueLifecycle` independently constructs a host/VM component fixture with opaque root and nested values, seeds synthetic current-format authorization, boots the actual server, reads inventory, edits VM notes, waits for database persistence and restarts the server. It checks exact opaque BSON values and unchanged originals. It does not remove collections from a full legacy snapshot to force boot. Full deployed/saved fixtures retain their separate refusal gates. The component fixture contains no legacy jobs, schedules or expiring records; original fixtures and index metadata are never activated.

`legacy-field-accounting.csv` accounts for every deployed-source declared field, excluding the later saved-source tag additions. Regenerate from the repository root with `go run ./scripts/legacy-field-accounting > docs/legacy-field-accounting.csv`. The ledger distinguishes known-field write preservation, opaque retention with unsupported behavior, conditional nested retention and explicit unverified/blocked fields. Declaration parity alone is not behavioral compatibility. In particular, retaining `Host.AgentTLSPort` and `VM.HasPassthrough` does not activate legacy routing or passthrough-aware operations.

All non-host/VM collections still require complete active write and recovery accounting. Guest Arch/GrowResult, alarms/affinity and tiered history have unsupported active semantics. At the Host/VM-only gate, application JSON backups did not retain the raw Mongo overlay. The following startup-entity gate adds a scoped overlay; it is still not a full-schema lossless substitute for raw BSON backups. No full-schema activation or legacy rollback is accepted by this component gate.

## Startup entities and scoped application backup recovery

The preservation registry now also covers User, Group and Role records. All five replacement plans preflight before any entity writes or username-owner retirement. Known credential and permission changes remain authoritative; opaque values never grant behavior or appear in public model responses.

Application exports from Mongo include `entity_bson_overlay` version 1 in private `store.json`, with a matching manifest feature requirement. It carries BSON for exactly Host, VM, User, Group and Role records, reconciled against the captured typed snapshot. Capture serializes with application saves. Unknown versions/collections, malformed or oversized BSON, identity conflicts, null envelopes, duplicate/case-ambiguous fields and incompatible opaque-container edits refuse. JSON persistence transports this data and prunes deleted identities after successful saves.

Mongo recovery is explicitly limited to an entirely empty destination. Both startup and the restore method check every existing collection through a separate read-only connection before index initialization. Ordinary Mongo saves reject recovery overlays. Recovery may leave a partial destination after a database failure: discard that isolated destination and retry from the unchanged backup; never overwrite an existing or partial destination. This requires a single application writer and does not provide cross-client transactions. Online restore remains disabled.

The versioned `synthetic-startup-entity-bson-v2` component acceptance uses the actual application to read and edit inventory and a group, export its backup, restore the verified archive into a fresh Mongo destination through application bootstrap, read the restored edits, take a second backup and restart. The fixture checks opaque values and unchanged originals. This is application-semantic evidence for the five named collections, not merely an archive byte-copy test.

**This is not full-schema lossless backup acceptance.** Other collections still need active write/restore accounting, and a JSON backup can still omit their unsupported fields. Full legacy startup refusal remains mandatory. Accepted-rebuild rollback is separate and unexecuted. Its accepted baseline is the pinned filesystem-equivalent recovery archive; exact serialized config/image-ID equality remains unproven. The earlier requirement for an unavailable original artifact is superseded by that explicitly accepted rebuild target, without claiming original byte reproducibility. UI, deployment and publication holds remain.

## Passive inventory overlay version 2

Version 2 extends the scoped overlay to storage pools and VM notes. Version 1 retains its original five-collection allowlist and is accepted for recovery; reconciliation upgrades it to version 2 without inventing missing original storage/notes bytes. Unknown versions and version-1 envelopes containing new collections refuse.

Storage identities are case-sensitive `HostID|Name`; empty, mismatched, duplicate and delimiter-ambiguous identities refuse. The BSON host field is `hostid`; a `host_id` alias is explicitly refused. VM notes require canonical lowercase identities matching `_id` and `vm_uuid`; malformed records no longer disappear silently on load. Conflicting nonempty VM-embedded notes and side records refuse. Clearing notes deletes their side record; recreating it cannot resurrect stale opaque values.

The `synthetic-passive-inventory-bson-v3` component acceptance adds storage and note originals, reads storage through the actual API, changes allocation through synthetic telemetry and edits notes, then repeats application backup/fresh restore/restart. This establishes passive inventory persistence and recovery, not storage operations on a host. The full-schema refusal, single-writer limitation, immutable raw originals and all promotion holds remain unchanged.

## Retirement deny-list overlay version 3

Version 3 adds `removed_hosts` to the scoped overlay. Versions 1 and 2 retain their original collection allowlists and wire manifest requirements. Retirement `_id` and typed `HostID` spelling remain exact; in-memory lookup keys are lowercase. Case-colliding identities, mismatched fields and unsupported underscored BSON aliases refuse before replacement writes. Updates preserve the original persisted spelling. Short-name/FQDN matching remains lookup behavior, never identity merging.

The `synthetic-retirement-entity-bson-v4` fixture retains nine original documents across eight collections, including two retirement records. Actual API acceptance lists records, refuses synthetic telemetry without creating inventory, preserves one record through backup/fresh restore/restart, and un-retires the other with a database durability check, restart and backup-overlay deletion check. It never calls host-delete, enrollment, certificate, command or agent endpoints. No host decommission or certificate behavior is claimed. All original/raw full-schema fixtures and refusal gates remain intact; rollback startup fixtures and runtime execution remain separately held.


### Guest report preservation (overlay version 4)

Guest cache records use a nested `entry` document, containing `payload` and
`updatedat`, with a separate root `updated_at` used by Mongo TTL. The former
inline loader did not match that writer. The strict nested loader now checks
identities, exact types, canonical BSON spellings and equal timestamps, refusing
malformed records before index initialization. Root/map identities are lowercase;
the payload UUID may retain letter case only when its lowercase value agrees.
Whitespace, cross-format aliases and conflicting representations are refused.

`Arch` and `GrowResult` round-trip as guest-reported data. This does not implement
architecture-aware guest updates, growth dispatch or the old guest identity and
cache eviction policies. A new report replaces known fields, including clearing
an omitted grow result. Unknown root fields remain opaque; a typed edit inside a
container with opaque descendants is refused rather than dropping its values.

The separate `synthetic-guest-report-bson-v1` acceptance retains two expired
synthetic originals, proves they are not refreshed or treated as fresh, receives
one current report, reads it through the VM API, restarts, creates an application
backup, restores into a fresh database, creates a second backup and restarts again.
The second expired report retains an opaque nested entry unchanged throughout.
The disposable history CI Mongo service has its TTL monitor explicitly disabled,
and the test verifies that condition. It never dispatches a guest update or grow
operation. Original source files remain unchanged. Overlay versions 1–3 retain
their original allowlists and manifest versions while upgrading in memory to v4.

This is conditional preservation evidence, not a cache-retention redesign:
ordinary Mongo TTL still expires guest records after 300 seconds, and the current
in-memory cache may subsequently rewrite an expired record. Stale VM guest fields
also have separate lifetime behavior. A migration must keep legacy TTL/jobs
inactive and retain raw originals indefinitely; full-schema activation remains
blocked until those and remaining semantic gates are addressed.


### Unsupported namespace refusal

Populated Mongo namespaces without a current persistence representation, including
legacy `alarms` and `affinity_rules`, now refuse before index initialization.
Cached connections repeat that gate on Load, Save and application snapshot export;
no backup archive is started when export cannot account for a namespace. Empty
unknown collections are left intact but are not declared compatible. Namespace
inspection errors refuse rather than being treated as an empty database.

JSON snapshots refuse unknown top-level fields, including null/empty unsupported
feature fields, before mutating the destination. Export remains closed after a
failed initial load, preventing an empty/default backup from omitting refused data.
The current private sidecar and
supported backup formats are unchanged. Nested model-field handling is outside
this batch; all previous overlay v1–v4 acceptance remains required.

Independent `synthetic-unsupported-namespace-bson-v1` refusal fixtures cover
alarms, affinity and a future namespace alongside an expired record. Offline
copy-to-staging precedes actual-app startup refusal, with originals and indexes
unchanged. A separate running-app test first exports a readable backup, then
verifies repeated export refusal after unsupported data appears on the cached
connection, with no partial archive or changed original. Neither full-schema
fixture is stripped or altered to force boot.

This closes namespace omission paths under the single-application-writer contract.
Inspection is not atomic against an external concurrent writer, and an allowlisted
collection does not establish compatibility of all its fields, indexes or behavior.
Alarms/affinity implementation and complete legacy activation remain unmet.

## Audit events: bounded active component (overlay v5)

The audit component supports canonical legacy `audit_events` records through
read/filter, application-generated append, chronological retention, restart,
application backup, fresh restore, second backup and restart. The native
acceptance fixture contains all ten deployed declared fields plus an opaque
Decimal128 value. Unknown action strings are displayable historical data;
interpreting or replaying their original operations is not supported.

Admission requires nonempty matching `_id`/`id`, nonzero BSON dates, exact declared
field types, and at most 10,000 events. Ambiguous aliases, duplicate identities,
and oversized input refuse before indexes or writes; no newest-only query or
silent deduplication approves partial input. The exact historical `actorid` alias is explicitly canonicalized to `actor_id`
through the existing strict decoder; conflicting, mistyped or mixed-case aliases
refuse. Offline originals remain immutable.

Ordering is explicit: ascending BSON millisecond time, then ID, with newest-first
reads. Appends use the same ordering before trimming the oldest events to 10,000;
JSON and Mongo restart therefore agree for tied or out-of-order timestamps.
Retained events preserve opaque BSON. Active-ring eviction is deliberate and
never deletes retained offline originals. Audit TTL remains disabled for legacy
preservation acceptance; this is not approval to activate the archived TTL index.
Overlay v5 reserves 10,000 audit records independently of the existing 10,000
other-record allowance, within the unchanged 16 MiB total raw-data bound. Original
v1–v4 backup manifests remain readable and are tested without rewriting them.

### Essential acceptance before this component is complete

- Strict, bounded BSON/JSON admission; byte-preserved originals and opaque values.
- Deterministic ordering and cap-boundary retention, including a full-ring backup
  with other inventory; no resurrection after intentional eviction.
- Actual application read/filter and durable generated append across restart.
- Backup/fresh restore/second backup/restart and original v1–v4 archive support.
- Independent exact-head review, passing exact-head CI and post-merge verification.

### Remaining activation and release blockers

Full-schema activation still requires per-collection field/reference/operation
semantics and full-fixture recovery. Alarms, affinity, legacy history/tag routing,
guest expiry/projections and routing/passthrough remain unresolved. The intentional
unknown namespace in the full fixture must receive an explicit supported meaning
or remain inactive; it cannot be deleted merely to obtain a passing boot. Legacy
jobs and TTL stay inactive. The archived writer loses five known opaque values,
so rollback remains separate original-snapshot recovery with explicit accounting
for later writes, not a lossless ongoing writer. Native quiescence, authorized UI
acceptance and the separate promotion gates remain release blockers.

Audit shipping/Discord delivery, new filtering features, indefinite active audit
retention and replay of historical actions are optional or separate components;
none is required to establish this bounded local audit reader/append/recovery path.

## Bounded API-token compatibility (overlay v6)

Canonical `api_tokens` records preserve all ten deployed fields and opaque BSON
through authentication usage updates, revocation, restart and backup recovery.
Missing Kind retains historical system-kind normalization; empty scopes inherit
owner permissions, while nonempty scopes intersect them. Expired, revoked,
orphaned and disabled-owner records remain preserved but cannot authenticate.
Unknown kinds/scopes, conflicting or noncanonical BSON aliases, mismatched IDs,
malformed hashes and incorrect field types refuse before indexes or writes.

Admission is bounded by 10,000 tokens, the existing shared 10,000 non-audit overlay
records and 16 MiB raw overlay total. Mint validates the candidate overlay before
mutation. Original BSON remains immutable, with no token TTL or pruning. Original
v1–v5 archive manifests remain readable. Bearer secrets are returned only at mint;
API record reads redact hashes, while private backups necessarily retain hashes.

The native synthetic acceptance exercises mint/auth/scope intersection, inactive
record refusal, LastUsedAt, revocation, graceful restart, backup/fresh restore and
second backup/restart. Mint/revoke retain existing asynchronous persistence;
crash-durable acknowledgement is not claimed. Token UI, rotation and permission
redesign are separate work. Full-schema activation, original-snapshot rollback,
post-upgrade-write accounting and release/UI gates remain incomplete.

## Bounded session compatibility (overlay v7)

The five deployed session fields now participate in strict bounded load/write
preservation and private backup recovery. `_id`, token and snapshot key must
agree; owner identity must be nonempty. Canonical BSON uses `userid`, `createdat`,
`expires_at` and `useragent`; the exact historical `expiresat` alias is accepted
only through the existing strict decoder. Conflicting/case-variant aliases,
incorrect types, null records and oversized inputs refuse before indexes/writes.
Absent or zero expiry retains the historical expired behavior, never an unlimited
session. Orphan/disabled-owner records cannot authenticate.

Local password login, cookie authentication, sliding seven-day expiry, logout,
graceful restart, backup/fresh restore and second backup are exercised by the
native synthetic acceptance. Renewal, expiry deletion, periodic purge and logout
schedule saves explicitly. Creation checks admission before inserting or changing
LastLoginAt and returns a detached copy. The limits remain 10,000 sessions within
the shared 10,000 non-audit records and 16 MiB overlay bound; Mongo admission
includes raw opaque bytes. Original v1–v6 archive manifests remain supported.

Logout, expired access, periodic purge and user deletion intentionally remove
active sessions. Backup reconciliation excludes removed identities, preventing
resurrection in a later restore. These active lifecycle removals do not delete the
separately retained immutable originals. TTL scanning remains disabled during
preservation acceptance, independently of application expiry logic. Private
backups retain session tokens needed for recovery; public evidence omits them.

Asynchronous saves do not establish crash-durable acknowledgement. LDAP/OIDC/TOTP
flows are outside this bounded local-password/session claim. Full-schema recovery,
post-upgrade-write accounting, native quiescence, UI and promotion gates remain HOLD.


## Bounded CPU/memory alarm compatibility (overlay v8)

Canonical per-ID `alarms` records preserve all eleven persisted deployed fields
and opaque BSON. Admission supports only `host.cpu_percent` and
`host.memory_percent`, at most 256 definitions within the shared non-audit record
and 16 MiB raw-overlay limits. Thresholds must be finite and in (5,100], duration
0–86400 seconds, and severity info/warning/critical. Incorrect types, ambiguous
aliases, mismatched identities and persisted derived firing state refuse before
indexes or mutation. Other metrics refuse even when disabled.

The 30-second worker evaluates stored telemetry, including offline hosts, with
case-insensitive host scopes (empty means all). VM scopes are retained but do not
filter these host metrics, matching the pinned source. A continuous breach at or
above threshold fires once after the hold; a value at or below threshold minus
five clears it. Edited, disabled and deleted definitions discard their transient
state. Restart reconstructs episodes from telemetry; firing state is never backed
up. Unchanged definitions retain their current episode across PUT.

Synthetic native acceptance exercises actual worker timing, CPU and memory,
scope exclusion, duration and hysteresis, API creation/edit/disable/delete,
graceful restart, backup/fresh restore and second backup/restart. Original BSON
remains immutable and unknown BSON survives known-field edits. Removed active
records cannot resurrect through backups. Original v1–v7 archive manifests
remain readable. Saves remain asynchronous, without crash-durable acknowledgement.
Notification events enter the existing dispatcher; remote delivery is unverified.

`host.offline`, `pool.used_percent`, `vm.unexpectedly_stopped` and
`agent.version_mismatch`, affinity, legacy history/tag representations and the
remaining full-schema semantics/recovery gates remain unsupported. Legacy jobs
and TTL remain inactive. Original-snapshot rollback and subsequent-write accounting,
native quiescence, UI execution and promotion gates remain HOLD.


The cached-backup unknown-namespace acceptance uses the immutable
`future_feature` fixture. It deliberately avoids inserting into a supported
collection while the application's post-backup audit save may still be running.
Malformed alarms remain covered by pre-index startup refusal and synchronous
cached-backend save/export refusal. This does not establish safe concurrent
external database writers; native quiescence remains a separate required gate.
The earlier cached-alarm fixture and reports remain retained as historical evidence.


## Six-metric alarm compatibility (same overlay v8)

The bounded alarm component now admits all six deployed metric names. CPU/memory
rules are unchanged. Host silence uses seconds since LastSeen, requires a threshold
of at least 60 seconds, treats zero/future LastSeen as non-breaching, and has no
percentage hysteresis. Agent mismatch trims whitespace and one lowercase `v`,
then compares strings for inequality; it does not establish which version is older.
An empty version on either side is non-breaching. Stateful thresholds must be zero;
nonzero legacy values refuse rather than being silently rewritten.

Pool usage is `(capacity-available)/capacity*100`, with host scope and the same
five-point percentage hysteresis. Nonpositive capacity pauses evaluation. Pool and
VM metrics evaluate online hosts only, including the deployed two-minute LastSeen
projection; skipped targets retain their episodes until reporting resumes. Deleted
targets are forgotten. VM matching uses UUID or name case-insensitively and ignores
Hosts scope, as deployed. The predicate is Autostart and state not equal-fold
`running`; it cannot distinguish operator shutdown from an unexpected stop.
The declared stopped/paused/crashed/unknown states and absent state retain that
predicate; undeclared states explicitly refuse.

Legacy display targets remain `hostID/poolName` and VM name. Ambiguous combined
pool targets or case-colliding selected VM names refuse, including offline inventory.
One VM (same nonempty UUID) that two hosts report, as during a migration, is one
target: it counts as running when it runs on any online host. A host whose reports
are refused is listed in System Health with the reason.
Checks run before startup indexes, configuration replacement, telemetry mutation,
save/export and snapshot decode. Unexpected invalid in-memory inventory blocks
evaluation and appears as `evaluation_error` on the alarm API. No target is silently
rekeyed or selected arbitrarily. Malformed BSON types/aliases and nonfinite pool
figures refuse. The single-application-writer limitation remains in force.

Native synthetic acceptance exercises all four additional predicates, real worker
fire/clear, rejected telemetry without mutation, edits, restart reconstruction,
backup/fresh restore and second backup/restart. Four immutable BSON originals with
opaque values are retained. Original v1–v8 archives remain readable; the format
stays v8 because no persisted field changed. PR95's failed run and PR96's correction
remain historical evidence. Remote notification delivery, VM stop-intent inference,
full-schema activation, lossless ongoing archived-writer rollback, native quiescence,
UI and promotion are not established by this component.
