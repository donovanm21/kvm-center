package main

// Tasks API (v5.48.1 PR-3b).
//
// Recent Tasks pane data. The SPA's bottom-of-screen pane
// reads from these endpoints + subscribes to SSE `command` and
// `command_progress` events for live updates.
//
// Three endpoints:
//   GET /api/tasks/recent?limit=N     — newest-first list
//   GET /api/tasks?since=<unix>       — incremental; for SPA reconnect
//   GET /api/tasks/<request_id>       — single-row detail
//
// RBAC: admins (`user.manage`) see everything. Non-admins see
// rows where ActorID matches their user ID. This mirrors the
// existing /api/admin/command-log pattern but extends visibility
// to self-initiated rows so an Operator can watch their own
// migration without an admin on shift.

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"kvm-center/internal/models"
)

// handleTasksRecent: GET /api/tasks/recent?limit=20
func handleTasksRecent(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid task query")
			return
		}
		for _, key := range []string{"host_id", "vm_uuid", "request_id"} {
			if values, ok := query[key]; ok && (len(values) != 1 || strings.TrimSpace(values[0]) == "") {
				writeError(w, http.StatusBadRequest, "expected one nonempty "+key)
				return
			}
		}
		limit := 20
		if v := query.Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		}
		// Apply the limit after visibility and target matching. Busy hosts
		// must not crowd another object's history out of the result.
		host, uuid, id := query.Get("host_id"), query.Get("vm_uuid"), query.Get("request_id")
		entries := make([]*models.CommandLogEntry, 0, limit)
		for _, task := range visibleTasks(store, r, 0) {
			if id != "" && task.RequestID != id {
				continue
			}
			if host != "" && task.HostID != host {
				continue
			}
			if uuid != "" && !strings.EqualFold(task.VMUUID, uuid) {
				continue
			}
			entries = append(entries, task)
			if len(entries) == limit {
				break
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"entries": entries,
			"count":   len(entries),
		})
	}
}

// handleTasksSince: GET /api/tasks?since=<unix>. Returns rows
// where SubmittedAt OR AppliedAt is at or after the given second
// boundary. Used by the SPA on tab-focus / reconnect to backfill
// anything that completed while the tab was hidden.
func handleTasksSince(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		since := time.Time{}
		if v := r.URL.Query().Get("since"); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				since = time.Unix(n, 0)
			}
		}
		all := visibleTasks(store, r, 0)
		out := []*models.CommandLogEntry{}
		for _, e := range all {
			if since.IsZero() {
				out = append(out, e)
				continue
			}
			if e.SubmittedAt.After(since) || (e.AppliedAt != nil && e.AppliedAt.After(since)) {
				out = append(out, e)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"entries": out,
			"count":   len(out),
			"now":     time.Now().Unix(),
		})
	}
}

// handleTaskByID: GET /api/tasks/<request_id>
func handleTaskByID(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/tasks/")
		id = strings.TrimSuffix(id, "/")
		if id == "" || strings.Contains(id, "/") {
			writeError(w, http.StatusBadRequest, "invalid request_id")
			return
		}
		u := userFromRequest(r)
		isAdmin := u != nil && requestAllows(store, r, models.PermUserManage)
		for _, e := range store.commandLog.List(0) {
			if e.RequestID != id {
				continue
			}
			if !isAdmin && (u == nil || e.ActorID != u.ID) {
				writeError(w, http.StatusForbidden, "not authorised to view this task")
				return
			}
			writeJSON(w, http.StatusOK, e)
			return
		}
		writeError(w, http.StatusNotFound, "task not found")
	}
}

// handleTasksStats: GET /api/tasks/stats?since=<unix>
//
// Aggregates the visible command_log into:
//   - by_outcome  — count per outcome (pending/success/failed/...)
//   - by_action   — count + average duration per action
//   - hourly      — counts bucketed by submitted_at hour for the
//     sparkline.
//
// Window aggregates include submissions in [since, now); completion time does
// not change membership. Running counts all visible pending records, including
// older submissions; pending does not necessarily mean executing.
//
// Returns the same RBAC slice as /api/tasks/recent: admins see the
// fleet, non-admins see their own.
func handleTasksStats(store *Store) http.HandlerFunc {
	return handleTasksStatsWithClock(store, time.Now)
}

func handleTasksStatsWithClock(store *Store, clock func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		// Match the second-resolution bounds returned to the client.
		now := clock().Truncate(time.Second)
		since := now.Add(-24 * time.Hour)
		if v := r.URL.Query().Get("since"); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				since = time.Unix(n, 0)
			}
		}
		all := visibleTasks(store, r, 0)

		byOutcome := map[string]int{}
		byAction := map[string]*actionStat{}
		hourly := map[int64]int{}
		running := 0
		for _, e := range all {
			if e.Outcome == "pending" && e.SubmittedAt.Before(now) {
				running++
			}
			if e.SubmittedAt.Before(since) || !e.SubmittedAt.Before(now) {
				continue
			}
			byOutcome[e.Outcome]++
			as := byAction[e.Action]
			if as == nil {
				as = &actionStat{Action: e.Action}
				byAction[e.Action] = as
			}
			as.Count++
			if e.AppliedAt != nil && !e.SubmittedAt.IsZero() {
				as.totalMs += e.AppliedAt.Sub(e.SubmittedAt).Milliseconds()
				as.completed++
			}
			h := e.SubmittedAt.Truncate(time.Hour).Unix()
			hourly[h]++
		}
		actions := []*actionStat{}
		for _, as := range byAction {
			if as.completed > 0 {
				as.AvgMs = int(as.totalMs / int64(as.completed))
			}
			actions = append(actions, as)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"since":      since.Unix(),
			"running":    running,
			"by_outcome": byOutcome,
			"by_action":  actions,
			"hourly":     hourly,
			"now":        now.Unix(),
		})
	}
}

type actionStat struct {
	Action    string `json:"action"`
	Count     int    `json:"count"`
	AvgMs     int    `json:"avg_ms"`
	totalMs   int64
	completed int
}

// visibleTasks returns command_log entries the caller is allowed
// to see, newest-first. limit=0 means no cap (caller slices).
func visibleTasks(store *Store, r *http.Request, limit int) []*models.CommandLogEntry {
	all := store.commandLog.List(limit)
	u := userFromRequest(r)
	if u == nil {
		return nil
	}
	if requestAllows(store, r, models.PermUserManage) {
		return all
	}
	out := all[:0]
	for _, e := range all {
		if e.ActorID == u.ID {
			out = append(out, e)
		}
	}
	return out
}
