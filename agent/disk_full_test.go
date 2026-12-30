package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// The server takes an answer without "success" for a lost one and keeps the VM
// busy, so a command that was certainly not started has to say so.
func TestCommandOnAFullDiskIsRefusedForGood(t *testing.T) {
	resetOutcomes(t)
	s := withOpsStore(t)
	s.db.SetMaxOpenConns(1) // the limit belongs to a connection
	if _, err := s.db.Exec(`PRAGMA max_page_count=1`); err != nil {
		t.Fatal(err)
	}
	run := func(id string) (int, *bool, string) {
		started := false
		w := dispatchForTest(models.CommandRequest{RequestID: id, Action: "DELETE_SNAPSHOT", VMName: "web", Params: map[string]string{"name": strings.Repeat("x", 100)}},
			func(w http.ResponseWriter, _ models.CommandRequest) { started = true; respond(w, true, "done") })
		var answer struct {
			Success *bool
			Message string
		}
		_ = json.Unmarshal(w.Body.Bytes(), &answer)
		if answer.Success != nil && started != *answer.Success {
			t.Errorf("%s: started=%v, but the answer is %s", id, started, w.Body)
		}
		return w.Code, answer.Success, answer.Message
	}
	// Until the last page is full, commands are accepted.
	var ok *bool
	var code int
	var msg string
	for i := 0; i < 500 && (ok == nil || *ok); i++ {
		if code, ok, msg = run("full-" + strings.Repeat("i", i)); ok == nil {
			t.Fatalf("no definite answer: %d", code)
		}
	}
	if code != http.StatusServiceUnavailable || ok == nil || *ok || !strings.Contains(msg, "is full") || !strings.Contains(msg, "nothing was started") {
		t.Errorf("%d %v %s", code, ok, msg)
	}

	// Space again: the same command is accepted.
	if _, err := s.db.Exec(`PRAGMA max_page_count=100000`); err != nil {
		t.Fatal(err)
	}
	if code, ok, msg := run("again"); code != http.StatusOK || ok == nil || !*ok {
		t.Errorf("with space again: %d %s", code, msg)
	}
}

// A request that may be at work is never reported as refused.
func TestKnownRequestIsNotReportedAsRefused(t *testing.T) {
	resetOutcomes(t)
	s := withOpsStore(t)
	req := models.CommandRequest{RequestID: "known", Action: "START", VMName: "web"}
	if claimed, err := s.ledgerClaim(t.Context(), req); err != nil || !claimed {
		t.Fatal(claimed, err)
	}
	req.VMName = "db" // the ID is bound to another command
	w := dispatchForTest(req, func(http.ResponseWriter, models.CommandRequest) { t.Error("started") })
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "success") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
