package main

// Operator-driven command cancellation (v5.48 PR-2f).
//
// `POST /api/command/cancel?request_id=<id>` looks up the command-
// log entry, finds the host that owns it, and proxies to the
// agent's `/command/cancel`. Updates the local command_log so the
// SPA reflects the cancellation immediately even if the agent's
// reconciliation tick hasn't landed yet.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"kvm-center/internal/models"
)

func handleCommandCancel(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		id := r.URL.Query().Get("request_id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "missing request_id")
			return
		}
		var body struct {
			Reason string `json:"reason"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		reason := body.Reason
		if reason == "" {
			reason = "cancelled by operator"
		}

		// Find the entry to learn which host owns it.
		var target *modelsCommandLogShim
		for _, e := range store.commandLog.List(0) {
			if e.RequestID == id {
				target = &modelsCommandLogShim{Action: e.Action, HostID: e.HostID, VMUUID: e.VMUUID, VMName: e.VMName, Outcome: e.Outcome}
				break
			}
		}
		if target == nil {
			writeError(w, http.StatusNotFound, "request_id not found in command log")
			return
		}
		if target.Outcome != "pending" {
			writeJSON(w, http.StatusOK, map[string]any{
				"request_id": id,
				"state":      target.Outcome,
				"note":       "already terminal; idempotent no-op",
			})
			return
		}

		// The audit log says who asked, also when it did not work.
		request := func(refusal string) {
			audit(store, r, AuditCommandCancel, "vm/"+target.VMUUID, map[string]string{
				"request_id": id, "action": target.Action, "host_id": target.HostID, "vm_name": target.VMName, "reason": reason,
			}, refusal == "", refusal)
		}
		refuse := func(status int, msg string) {
			request(msg)
			writeError(w, status, msg)
		}
		addr := store.GetHostAgentAddr(target.HostID)
		if addr == "" {
			refuse(http.StatusServiceUnavailable, "host has no agent address")
			return
		}
		buf, _ := json.Marshal(map[string]string{"reason": reason})
		endpoint := fmt.Sprintf("http://%s/command/cancel?request_id=%s", addr, url.QueryEscape(id))
		client := store.newAgentClient(target.HostID, 10*time.Second)
		resp, err := client.Post(endpoint, "application/json", bytes.NewReader(buf))
		if err != nil {
			refuse(http.StatusBadGateway, "agent cancel failed: "+err.Error())
			return
		}
		defer resp.Body.Close()
		respBody, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			refuse(http.StatusBadGateway, "incomplete agent cancellation response; outcome remains pending")
			return
		}
		if resp.StatusCode >= 400 {
			refuse(relayedStatus(resp.StatusCode), agentRefusal(resp.StatusCode, respBody))
			return
		}

		var result struct {
			RequestID string `json:"request_id"`
			State     string `json:"state"`
		}
		if json.Unmarshal(respBody, &result) != nil || result.RequestID != id {
			refuse(http.StatusBadGateway, "unconfirmed agent cancellation response; outcome remains pending")
			return
		}
		switch result.State {
		case "cancellation_requested", "pending", "running":
			request("")
			// Retain the original pending deadline and reconciliation. A signal
			// request is not terminal execution, and must not emit completion.
			writeJSON(w, http.StatusAccepted, map[string]string{"request_id": id, "state": "cancellation_requested"})
			return
		case "success", "failed", "cancelled", "unknown":
			request("")
		default:
			refuse(http.StatusBadGateway, "unknown cancellation state; outcome remains pending")
			return
		}

		if !store.commandLog.Update(id, result.State, reason, http.StatusOK, false) {
			writeError(w, http.StatusConflict, "command was resolved while the cancellation was in flight; inspect the recorded resolution and agent state")
			return
		}
		store.hub.Publish(EventCommand, map[string]any{
			"request_id": id,
			"outcome":    result.State,
			"host_id":    target.HostID,
			"action":     target.Action,
		})
		auditSystem(store, "command.cancellation_result", "vm/"+target.VMUUID, map[string]string{
			"request_id": id,
			"action":     target.Action,
			"host_id":    target.HostID,
			"vm_name":    target.VMName,
			"reason":     reason,
		}, true, "")
		// PR-3d: deliver cancel notification.
		notifyTaskOutcome(store, &models.CommandLogEntry{
			RequestID: id,
			Action:    target.Action,
			HostID:    target.HostID,
			VMUUID:    target.VMUUID,
			VMName:    target.VMName,
		}, result.State, reason)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(respBody)
	}
}

// modelsCommandLogShim is a minimal copy of the fields handler
// needs from a CommandLogEntry — kept local so the import surface
// of this file stays tiny.
type modelsCommandLogShim struct {
	Action  string
	HostID  string
	VMUUID  string
	VMName  string
	Outcome string
}
