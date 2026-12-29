package main

// Real-time command progress fan-out (v5.48.1 PR-3a).
//
// Agents POST CommandProgressFrame payloads to
// `/api/agent/command-progress` while a long-running action is in
// flight. We persist the latest frame onto the command_log entry
// (so a fresh SPA page load shows the current phase + percent
// without an SSE warm-up) and broadcast the same payload as an
// SSE `command_progress` event so already-connected clients get
// real-time updates.
//
// Frequency is low: agents are expected to emit a frame every few
// seconds at most. The frame schema mirrors the existing
// MigrationProgress gRPC message so a future converged transport
// is a structural rename.
//
// Auth: agents have no session, so the route is public to the session
// middleware and checks the enrolment certificate itself. A host may only
// report on commands that were sent to it.

import (
	"encoding/json"
	"net/http"
	"time"

	"kvm-center/internal/models"
)

func handleAgentCommandProgress(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		caller := store.certifiedAgentHost(r)
		if caller == "" {
			writeError(w, http.StatusUnauthorized, "current enrolment certificate required")
			return
		}
		var frame models.CommandProgressFrame
		if err := json.NewDecoder(r.Body).Decode(&frame); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}
		if frame.RequestID == "" {
			writeError(w, http.StatusBadRequest, "request_id required")
			return
		}
		if frame.ProgressPct < 0 {
			frame.ProgressPct = 0
		}
		if frame.ProgressPct > 100 {
			frame.ProgressPct = 100
		}
		if frame.ReportedAt == 0 {
			frame.ReportedAt = time.Now().Unix()
		}
		hostID, known := store.commandLog.HostID(frame.RequestID)
		if !known {
			// The agent may be ahead of the server; nothing to update.
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
		if !sameAgentHost(caller, hostID) {
			writeError(w, http.StatusForbidden, "command belongs to another host")
			return
		}
		frame.HostID = hostID

		// Persist the latest frame on the command_log entry.
		store.commandLog.RecordProgress(frame.RequestID, &frame)

		// Fan out via SSE for any already-connected SPAs.
		store.hub.Publish(EventCommandProgress, map[string]any{
			"request_id":   frame.RequestID,
			"host_id":      frame.HostID,
			"action":       frame.Action,
			"vm_uuid":      frame.VMUUID,
			"vm_name":      frame.VMName,
			"phase":        frame.Phase,
			"progress_pct": frame.ProgressPct,
			"detail":       frame.Detail,
			"reported_at":  frame.ReportedAt,
		})

		// PR-1c reconciler heartbeat: a fresh progress frame is
		// proof-of-life. Bump LastPolledAt so the reconciler doesn't
		// race the agent for outcome-cache lookups.
		store.commandLog.RecordPoll(frame.RequestID, time.Now())

		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
