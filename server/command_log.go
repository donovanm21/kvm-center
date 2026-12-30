package main

// Durable command log for every mutating /api/command invocation.
// Enables:
//   - Idempotent retries: server mints/accepts a request_id, agent
//     returns cached outcome on replay (Tier S #4).
//   - Post-crash reconciliation: boot walks entries stuck in
//     "pending" and drives them to terminal state or marks
//     "unknown" for operator attention.
//   - Auditability: every mutation has one durable row with
//     actor + params + outcome + timing that outlives the
//     in-flight reply.
//
// Storage: on Mongo, the mcoCommandLog collection with a TTL on
// expires_at (set to SubmittedAt + commandLogRetentionDays when the
// entry goes terminal). On the JSON backend, a bounded in-memory
// slice capped at commandLogSliceCap — enough for reconciliation
// across a crash, not a substitute for Mongo in production.

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"kvm-center/internal/models"
)

const (
	commandLogRetentionDays = 30
	commandLogSliceCap      = 5000
	// pendingReconcileAge is how long a "pending" entry must sit
	// before the boot reconciler gives up and marks it "unknown".
	// Used as the fallback when InflightUntil is unset (pre-5.47.2
	// entries persisted across an upgrade). Longer than the longest
	// realistic synchronous command (a storage-copy migration can run
	// 30+ minutes), shorter than a full day.
	pendingReconcileAge = 45 * time.Minute
	// outcomeReconcileWindow (v5.47.2+) is how long after submission
	// the server should keep polling an agent for the outcome of a
	// command whose initial HTTP call timed out. Once this elapses
	// without a terminal answer, the entry transitions pending →
	// unknown so the operator can resolve it manually.
	outcomeReconcileWindow = 30 * time.Minute
)

// NewRequestID returns a 128-bit random token encoded as 32 hex
// chars. Not UUID-formatted because we don't need interop with any
// external system — just collision resistance.
func NewRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "req_" + hex.EncodeToString(b[:])
}

// CommandLog is the in-memory index of recent CommandLogEntry
// records. The Mongo backend writes through to disk on every
// Record/Update call; the JSON backend relies on the periodic
// store.Save() tick like every other mutable collection.
type CommandLog struct {
	resolveMu sync.Mutex      // serialize resolution acknowledgement and retries
	resolving map[string]bool // protect unacknowledged resolutions from cap eviction
	mu        sync.Mutex
	entries   map[string]*models.CommandLogEntry
}

func NewCommandLog() *CommandLog {
	return &CommandLog{entries: make(map[string]*models.CommandLogEntry)}
}

// Record inserts a new pending entry. If an entry with the same
// request_id already exists it is returned unchanged AND the second
// return is true — caller uses this to short-circuit replay at the
// server boundary without even calling the agent.
func (l *CommandLog) Record(entry *models.CommandLogEntry) (*models.CommandLogEntry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recordLocked(entry)
}

func (l *CommandLog) recordLocked(entry *models.CommandLogEntry) (*models.CommandLogEntry, bool) {
	if existing, ok := l.entries[entry.RequestID]; ok {
		snapshot := *existing
		snapshot.Params = maps.Clone(existing.Params)
		return &snapshot, true
	}
	cp := *entry
	cp.Params = maps.Clone(entry.Params)
	cp.Message = storedText(cp.Message)
	l.entries[entry.RequestID] = &cp
	l.enforceCap()
	snapshot := cp
	snapshot.Params = maps.Clone(cp.Params)
	return &snapshot, false
}

// Update records an agent outcome. It returns false when the request ID
// is absent or an immutable operator resolution already won. Callers must
// suppress outcome side effects when the update is rejected.
func (l *CommandLog) Update(requestID, outcome, message string, statusCode int, replayed bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[requestID]
	if !ok || e.Resolution != nil {
		return false
	}
	now := time.Now()
	e.AppliedAt = &now
	e.Outcome = outcome
	e.Message = storedText(message)
	e.StatusCode = statusCode
	e.Replayed = replayed
	if outcome != "pending" {
		exp := now.Add(commandLogRetentionDays * 24 * time.Hour)
		e.ExpiresAt = &exp
	}
	return true
}

// Pending returns the entries still in-flight older than minAge.
// Boot reconciler iterates this set to resolve stale records.
//
// Entries with InflightUntil set (v5.47.2+) are only returned if the
// deadline has passed — these are tracked by the live reconciler, so
// the boot/stranded sweep should leave them alone until they expire.
func (l *CommandLog) Pending(minAge time.Duration) []*models.CommandLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-minAge)
	var out []*models.CommandLogEntry
	for _, e := range l.entries {
		if e.Outcome != "pending" {
			continue
		}
		if !e.InflightUntil.IsZero() {
			if now.Before(e.InflightUntil) {
				continue
			}
		} else if !e.SubmittedAt.Before(cutoff) {
			continue
		}
		cp := *e
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SubmittedAt.Before(out[j].SubmittedAt) })
	return out
}

// InflightForReconcile (v5.47.2+) returns the entries the live
// reconciler should poll right now: pending, with InflightUntil set
// and not yet expired, where the last poll (if any) is older than
// pollInterval. The caller iterates this set, hits each agent's
// /command-outcome endpoint, and either Updates the entry or calls
// RecordPoll. Entries past InflightUntil are deliberately excluded
// — the periodic stranded sweep handles those.
func (l *CommandLog) InflightForReconcile(now time.Time, pollInterval time.Duration) []*models.CommandLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []*models.CommandLogEntry
	for _, e := range l.entries {
		if e.Outcome != "pending" {
			continue
		}
		if e.InflightUntil.IsZero() || !now.Before(e.InflightUntil) {
			continue
		}
		if !e.LastPolledAt.IsZero() && now.Sub(e.LastPolledAt) < pollInterval {
			continue
		}
		cp := *e
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SubmittedAt.Before(out[j].SubmittedAt) })
	return out
}

// MarkPending (v5.47.2+) keeps an entry in the "pending" outcome
// after its initial HTTP call to the agent failed (transport error /
// deadline exceeded / 5xx). It records the deadline at which the
// reconciler should give up if it still hasn't reached a terminal
// answer, plus a human-readable message describing the timeout.
//
// No-op if the entry isn't currently pending — callers don't need to
// guard against the agent racing the reconciler to a terminal state.
func (l *CommandLog) MarkPending(requestID string, inflightUntil time.Time, message string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[requestID]
	if !ok {
		return
	}
	if e.Outcome != "pending" {
		return
	}
	e.InflightUntil = inflightUntil
	if message != "" {
		e.Message = storedText(message)
	}
}

// HostID returns the host a command was sent to.
func (l *CommandLog) HostID(requestID string) (hostID string, known bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[requestID]
	if !ok {
		return "", false
	}
	return e.HostID, true
}

// RecordProgress (v5.48.1+) updates the LastProgress field on an
// entry. Used by the /api/agent/command-progress endpoint when the
// agent streams an in-flight progress frame. Updates only when the
// row is still in `pending` outcome — terminal entries shouldn't
// retroactively grow progress bars.
func (l *CommandLog) RecordProgress(requestID string, frame *models.CommandProgressFrame) {
	if requestID == "" || frame == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[requestID]
	if !ok {
		return
	}
	if e.Outcome != "pending" {
		return
	}
	cp := *frame
	e.LastProgress = &cp
}

// RecordPoll (v5.47.2+) bumps an entry's LastPolledAt without
// changing any other field. The reconciler calls this after a
// non-terminal poll (network error or 404 from the agent) to
// rate-limit the next attempt.
func (l *CommandLog) RecordPoll(requestID string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.entries[requestID]; ok && e.Resolution == nil {
		e.LastPolledAt = at
	}
}

// List returns the most recent entries, newest first, capped at
// `limit` (0 = no cap). Used for the admin UI + debug endpoints.
func (l *CommandLog) List(limit int) []*models.CommandLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]*models.CommandLogEntry, 0, len(l.entries))
	for _, e := range l.entries {
		cp := *e
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SubmittedAt.After(out[j].SubmittedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// snapshot returns the current entries for persistence. Called by
// the backend Save path.
func (l *CommandLog) snapshot() map[string]*models.CommandLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]*models.CommandLogEntry, len(l.entries))
	for k, v := range l.entries {
		cp := *v
		out[k] = &cp
	}
	return out
}

// replace swaps the in-memory set, typically called from Load.
func (l *CommandLog) replace(m map[string]*models.CommandLogEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = make(map[string]*models.CommandLogEntry, len(m))
	for k, v := range m {
		cp := *v
		// The request that waited for this answer ended with the server. Let the
		// reconciler ask the agent. (MongoDB returns no zero time.)
		if cp.Outcome == "pending" && cp.InflightUntil.Year() <= 1 {
			cp.InflightUntil = cp.SubmittedAt.Add(pendingReconcileAge)
		}
		l.entries[k] = &cp
	}
	l.enforceCap()
}

// reconcileStrandedCommands flips every "pending" entry whose agent gave no
// final answer in time to "unknown". It runs at boot and every few minutes.
// We deliberately do NOT retry — we don't know whether the agent
// already applied the command (lost response) or didn't see it at
// all (dropped connection). Either outcome might be correct; the
// operator has to look and decide. The admin UI surfaces them with
// enough context (actor, action, target, submitted_at) to resolve
// manually.
func reconcileStrandedCommands(store *Store) {
	if store == nil || store.commandLog == nil {
		return
	}
	pending := store.commandLog.Pending(pendingReconcileAge)
	if len(pending) == 0 {
		return
	}
	log.Printf("command-reconcile: found %d stranded command entries, marking unknown", len(pending))
	const reason = "the agent gave no final answer in time; outcome undetermined — check the target VM state and resolve manually"
	for _, e := range pending {
		if !store.commandLog.Update(e.RequestID, "unknown", reason, 0, false) {
			continue
		}
		store.hub.Publish(EventCommand, eventPayload(e.RequestID, "unknown", e.HostID, e.Action))
		auditSystem(store, "command.stranded", "vm/"+e.VMUUID, map[string]string{
			"request_id": e.RequestID,
			"action":     e.Action,
			"host_id":    e.HostID,
			"vm_name":    e.VMName,
		}, false, "no final answer from the agent")
		notifyTaskOutcome(store, e, "unknown", reason)
	}
}

// handleCommandLog exposes the command log to the admin UI. Admin-
// gated (user.manage). Query params:
//
//	?limit=N       — cap results at N (default 200)
//	?outcome=...   — filter by outcome (pending, success, failed, unknown)
func handleCommandLog(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		limit := 200
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 2000 {
				limit = n
			}
		}
		outcome := r.URL.Query().Get("outcome")
		entries := store.commandLog.List(0) // filter then cap below
		if outcome != "" {
			filt := entries[:0]
			for _, e := range entries {
				if e.Outcome == outcome {
					filt = append(filt, e)
				}
			}
			entries = filt
		}
		if len(entries) > limit {
			entries = entries[:limit]
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"entries": entries,
			"count":   len(entries),
		})
	}
}

// enforceCap drops the oldest TERMINAL entries until len <= cap.
// Pending entries always stick around so the reconciler can find
// them. Must be called with l.mu held.
func (l *CommandLog) enforceCap() {
	if len(l.entries) <= commandLogSliceCap {
		return
	}
	type kv struct {
		id string
		e  *models.CommandLogEntry
	}
	terminals := make([]kv, 0, len(l.entries))
	for k, v := range l.entries {
		if v.Outcome != "pending" && !l.resolving[k] {
			terminals = append(terminals, kv{k, v})
		}
	}
	sort.Slice(terminals, func(i, j int) bool {
		return terminals[i].e.SubmittedAt.Before(terminals[j].e.SubmittedAt)
	})
	excess := len(l.entries) - commandLogSliceCap
	for i := 0; i < excess && i < len(terminals); i++ {
		delete(l.entries, terminals[i].id)
	}
}
