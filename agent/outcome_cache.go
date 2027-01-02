package main

// Per-request_id outcome cache — the agent's half of the idempotency
// substrate (Tier S #4, v5.32.17). The server records a command_log
// entry before dispatching; we store the agent's response here so a
// retry with the same request_id short-circuits to the cached reply
// instead of re-executing virsh. Eliminates double-applies when the
// network drops the response mid-flight.
//
// Completed replies are kept in memory for exact replay. The operations
// store provides durable replay across restart; command_admission.go
// separately tracks running IDs so the cache TTL cannot admit a duplicate.

import (
	"context"
	"net/http"
	"sync"
	"time"
)

const (
	// outcomeCacheTTL must outlive the server's outcomeReconcileWindow
	// (30 m, command_log.go) so the reconciler can always recover an
	// agent-side outcome before the cached entry is evicted. PR-2a
	// replaces this in-memory cache with a SQLite ops.db on disk;
	// until then we hold cached replies for 35 m.
	outcomeCacheTTL    = 35 * time.Minute
	outcomeCacheMaxLen = 1024
)

type cachedOutcome struct {
	status int
	body   []byte
	at     time.Time
}

type outcomeCache struct {
	mu      sync.Mutex
	entries map[string]cachedOutcome
}

var outcomes = &outcomeCache{entries: make(map[string]cachedOutcome)}

func (c *outcomeCache) get(id string) (cachedOutcome, bool) {
	if id == "" {
		return cachedOutcome{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok {
		return cachedOutcome{}, false
	}
	if time.Since(e.at) > outcomeCacheTTL {
		delete(c.entries, id)
		return cachedOutcome{}, false
	}
	return e, true
}

func (c *outcomeCache) put(id string, status int, body []byte) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// If we've overflowed, sweep expired entries first. If still
	// over, drop the oldest. Simple and bounded.
	if len(c.entries) >= outcomeCacheMaxLen {
		c.sweepLocked()
		if len(c.entries) >= outcomeCacheMaxLen {
			var oldestID string
			var oldestAt time.Time
			for k, v := range c.entries {
				if oldestID == "" || v.at.Before(oldestAt) {
					oldestID = k
					oldestAt = v.at
				}
			}
			delete(c.entries, oldestID)
		}
	}
	cp := make([]byte, len(body))
	copy(cp, body)
	c.entries[id] = cachedOutcome{status: status, body: cp, at: time.Now()}
}

// sweepLocked purges expired entries. Caller must hold c.mu.
func (c *outcomeCache) sweepLocked() {
	now := time.Now()
	for k, v := range c.entries {
		if now.Sub(v.at) > outcomeCacheTTL {
			delete(c.entries, k)
		}
	}
}

// lookup (v5.47.2+) returns a structured view of a cached outcome
// for the server's reconciler. Returns ok=false if the entry isn't
// in cache or has expired. The agent's HTTP body shape for /command
// is `{success, message, ...}` so we surface those alongside the
// raw status code and the body for callers that want to re-parse.
//
// v5.48 (PR-2a): read-through to ops.db on in-memory miss. The
// in-memory cache only knows about outcomes since the last agent
// restart; ops.db retains them for 7 days, which lets the server's
// reconciler resolve commands even after an agent restart blew the
// cache. Only terminal rows (success/failed/cancelled/unknown)
// surface from the DB — pending/running rows aren't an outcome.
func (c *outcomeCache) lookup(id string) (status int, body []byte, cachedAt time.Time, ok bool) {
	if e, hit := c.get(id); hit {
		return e.status, e.body, e.at, true
	}
	if ops == nil || id == "" {
		return 0, nil, time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), opsLookupDeadline)
	defer cancel()
	op, err := ops.Get(ctx, id)
	if err != nil || op == nil {
		return 0, nil, time.Time{}, false
	}
	if !IsTerminalOpState(op.State) {
		return 0, nil, time.Time{}, false
	}
	status, body, cachedAt, ok = synthesizeOutcomeFromOp(op)
	if op.State == OpStateUnknown {
		// A duplicate command must still be refused, but a poll has no
		// final HTTP status to report. A synthetic 500 ends reconciliation.
		status = 0
	}
	return status, body, cachedAt, ok
}

// recorderWriter captures the response bytes + status so the outcome
// cache can replay them verbatim on a retry.
type recorderWriter struct {
	http.ResponseWriter
	status int
	body   []byte
}

func (rw *recorderWriter) WriteHeader(code int) {
	if rw.status == 0 {
		rw.status = code
	}
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *recorderWriter) Write(p []byte) (int, error) {
	if rw.status == 0 {
		rw.status = http.StatusOK
	}
	rw.body = append(rw.body, p...)
	return rw.ResponseWriter.Write(p)
}
