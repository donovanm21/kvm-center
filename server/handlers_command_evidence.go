package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"kvm-center/internal/models"
)

// Pointers distinguish a reported false or zero from a missing observation.
// Only expose dispatch fields we understand, never arbitrary agent output.
type taskDispatch struct {
	Durable               bool  `json:"durable"`
	WorkerReturned        *bool `json:"worker_returned"`
	CancellationRequested *bool `json:"cancellation_requested"`
	TargetAdmissionClosed *bool `json:"target_admission_closed"`
	UnresolvedAdmissions  *int  `json:"unresolved_admissions"`
	PowerDispatchDrained  *bool `json:"power_dispatch_drained"`
}

func (d *taskDispatch) valid() bool {
	return d.Durable && d.WorkerReturned != nil && d.CancellationRequested != nil &&
		d.TargetAdmissionClosed != nil && d.UnresolvedAdmissions != nil && *d.UnresolvedAdmissions >= 0 &&
		d.PowerDispatchDrained != nil && *d.PowerDispatchDrained == (*d.TargetAdmissionClosed && *d.UnresolvedAdmissions == 0)
}

type commandEvidence struct {
	RequestID string        `json:"request_id"`
	HostID    string        `json:"host_id"`
	CheckedAt time.Time     `json:"checked_at"`
	Outcome   string        `json:"outcome"`
	Dispatch  *taskDispatch `json:"dispatch,omitempty"`
}

// Inspection must not advance reconciliation, resolve the command or imply
// that native work has stopped. The recorded host may no longer own the VM.
func commandEvidenceRoute(store *Store) http.Handler {
	return requirePerm(store, models.PermUserManage, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		ids := r.URL.Query()["request_id"]
		if len(ids) != 1 || ids[0] == "" || len(ids[0]) > 256 {
			writeError(w, http.StatusBadRequest, "one request_id is required")
			return
		}
		id := ids[0]
		host, known := store.commandLog.HostID(id)
		if !known {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		addr := store.GetHostAgentAddr(host)
		if addr == "" {
			writeError(w, http.StatusServiceUnavailable, "recorded agent unavailable")
			return
		}
		report, ok := readCommandEvidence(store, r, host, addr, id)
		if !ok {
			writeError(w, http.StatusBadGateway, "no matching report available from the recorded agent")
			return
		}
		writeJSON(w, http.StatusOK, report)
	}))
}

func readCommandEvidence(store *Store, r *http.Request, host, addr, id string) (*commandEvidence, bool) {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://"+addr+"/command-outcome?request_id="+url.QueryEscape(id), nil)
	if err != nil {
		return nil, false
	}
	resp, err := store.newAgentClient(host, reconcilerHTTPTimeout).Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var result models.CommandOutcomeResponse
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil || result.RequestID != id {
		return nil, false
	}
	switch result.Outcome {
	case "running", "success", "failed", "unknown":
	default:
		return nil, false
	}
	report := &commandEvidence{RequestID: id, HostID: host, CheckedAt: time.Now().UTC(), Outcome: result.Outcome}
	if len(result.Dispatch) > 0 {
		var dispatch taskDispatch
		if json.Unmarshal(result.Dispatch, &dispatch) != nil || !dispatch.valid() {
			return nil, false
		}
		report.Dispatch = &dispatch
	}
	return report, true
}
