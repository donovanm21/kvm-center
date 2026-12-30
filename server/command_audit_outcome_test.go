package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

func TestCommandAuditMatchesObservedOutcome(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body, outcome string
		success       bool
	}{
		{"nonowned rejection", 403, `{"success":false,"message":"not owned"}`, "failed", false},
		{"successful command", 200, `{"success":true,"message":"done"}`, "success", true},
		{"application failure", 200, `{"success":false,"message":"already active"}`, "failed", false},
		{"truncated response", 200, `{"success":true}`, "pending", false},
		{"async", 202, `{"success":true,"message":"accepted"}`, "pending", false},
		{"unknown server error", 500, `unavailable`, "pending", false},
		{"rejection without flag", 409, `{"message":"conflict"}`, "failed", false},
		{"contradictory HTTP refusal", 403, `{"success":true}`, "failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, u := migrationFixture(t)
			s.roles["migration-role"].Permissions = []string{models.PermVMLifecycle}
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.name == "truncated response" {
					w.Header().Set("Content-Length", "1000")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer agent.Close()
			addr := strings.TrimPrefix(agent.URL, "http://")
			_, port, _ := net.SplitHostPort(addr)
			s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
			req := models.APICommandRequest{HostID: "source", VMUUID: "fixture-uuid", Action: "START", RequestID: "audit-fixture"}
			w := migrationRequest(s, u, req)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			events, _ := s.GetAuditEvents(AuditFilter{})
			count := 0
			for _, e := range events {
				if e.Action == AuditVMAction {
					count++
					if e.Success != tc.success || e.Detail["outcome"] != tc.outcome || e.Detail["request_id"] != req.RequestID {
						t.Fatalf("audit mismatch: %+v", e)
					}
					if !e.Success && e.Error == "" {
						t.Fatal("missing outcome explanation")
					}
				}
			}
			if count != 1 {
				t.Fatalf("audit count %d", count)
			}
		})
	}
}
func TestCommandAuditEarlyRefusalAndCachedOutcome(t *testing.T) {
	for _, outcome := range []string{"early", "success", "failed", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			s, u := migrationFixture(t)
			s.roles["migration-role"].Permissions = []string{models.PermVMLifecycle}
			s.hosts["source"].AgentPort = 1
			req := models.APICommandRequest{HostID: "source", VMUUID: "fixture-uuid", Action: "START", RequestID: "cached-audit"}
			if outcome == "early" {
				req.HostID = "missing"
			} else {
				s.commandLog.Record(&models.CommandLogEntry{RequestID: req.RequestID, Action: "START", HostID: req.HostID, VMUUID: req.VMUUID, Outcome: outcome, StatusCode: 200})
			}
			migrationRequest(s, u, req)
			events, _ := s.GetAuditEvents(AuditFilter{})
			if len(events) != 1 || events[0].Success != (outcome == "success") {
				t.Fatalf("unexpected audit %+v", events)
			}
			expected := outcome
			if outcome == "early" {
				expected = "failed"
			}
			if events[0].Detail["outcome"] != expected {
				t.Fatal(events[0].Detail)
			}
		})
	}
}

func TestCommandAuditTransportUncertainty(t *testing.T) {
	s, u := migrationFixture(t)
	s.roles["migration-role"].Permissions = []string{models.PermVMLifecycle}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer agent.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
	s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
	w := migrationRequest(s, u, models.APICommandRequest{HostID: "source", VMUUID: "fixture-uuid", Action: "START", RequestID: "transport-audit"})
	if w.Code != 502 {
		t.Fatal(w.Code)
	}
	events, _ := s.GetAuditEvents(AuditFilter{})
	if len(events) != 1 || events[0].Success || events[0].Detail["outcome"] != "pending" {
		t.Fatalf("uncertainty lost: %+v", events)
	}
}
func TestCommandAuditPendingLiveReplay(t *testing.T) {
	s, u := migrationFixture(t)
	s.hosts["source"].AgentPort = 1
	s.commandLog.Record(&models.CommandLogEntry{RequestID: "pending-audit", Action: "MIGRATE", HostID: "source", VMUUID: "fixture-uuid", Outcome: "pending"})
	w := migrationRequest(s, u, models.APICommandRequest{HostID: "source", VMUUID: "fixture-uuid", Action: "MIGRATE", RequestID: "pending-audit"})
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	events, _ := s.GetAuditEvents(AuditFilter{})
	if len(events) != 1 || events[0].Success || events[0].Action != AuditMigrationStart || events[0].Detail["outcome"] != "pending" {
		t.Fatalf("pending replay audit: %+v", events)
	}
}

func TestRequestIDOfAnotherCommandIsRefused(t *testing.T) {
	first := models.APICommandRequest{RequestID: "used", HostID: "source", VMUUID: "fixture-uuid", VMName: "web", Action: "SNAPSHOT", Params: map[string]string{"name": "a"}}
	for _, outcome := range []string{"success", "pending"} {
		for name, change := range map[string]func(*models.APICommandRequest){
			"":          func(*models.APICommandRequest) {},
			"action":    func(r *models.APICommandRequest) { r.Action = "DELETE_SNAPSHOT" },
			"VM":        func(r *models.APICommandRequest) { r.VMUUID, r.VMName = "other-uuid", "db" },
			"parameter": func(r *models.APICommandRequest) { r.Params = map[string]string{"name": "b"} },
			"missing":   func(r *models.APICommandRequest) { r.Params = nil },
			"user":      nil,
		} {
			s, u := migrationFixture(t)
			s.roles["migration-role"].Permissions = []string{models.PermVMSnapshot}
			s.hosts["source"].AgentPort = 1
			recorded := &models.CommandLogEntry{RequestID: first.RequestID, Action: first.Action, HostID: first.HostID, VMUUID: first.VMUUID, VMName: first.VMName,
				Params: first.Params, ActorID: u.ID, Outcome: outcome, StatusCode: 200}
			again := first
			if change != nil {
				change(&again)
			} else {
				recorded.ActorID = "somebody-else"
			}
			s.commandLog.Record(recorded)
			w := migrationRequest(s, u, again)
			refused := w.Code == http.StatusConflict && strings.Contains(w.Body.String(), "another command")
			if refused != (name != "") {
				t.Errorf("%s, other %q: %d %s", outcome, name, w.Code, w.Body)
			}
			if entry := s.commandLog.List(0)[0]; name != "" && entry.Outcome != outcome {
				t.Errorf("%s, other %q: the recorded command became %s", outcome, name, entry.Outcome)
			}
		}
	}
}

func TestCommandAuditSaysWhatWasAskedFor(t *testing.T) {
	for _, tc := range []struct {
		action string
		params map[string]string
		want   map[string]string
	}{
		{"SNAPSHOT", map[string]string{"name": "before"}, map[string]string{"name": "before"}},
		{"REVERT_SNAPSHOT", map[string]string{"name": "before"}, map[string]string{"name": "before"}},
		{"DELETE_SNAPSHOT", map[string]string{"name": strings.Repeat("n", 1000)}, map[string]string{"name": strings.Repeat("n", 300)}},
		{"CHANGE_MEDIA", map[string]string{"media_action": "insert", "target": "sda", "path": "/pool/a.iso"}, map[string]string{"media_action": "insert", "target": "sda", "path": "/pool/a.iso"}},
		{"EDIT_VM", map[string]string{"vcpus": "2", "autostart": "false", "boot_dev": "cdrom", "unknown": "x"}, map[string]string{"vcpus": "2", "autostart": "false", "boot_dev": "cdrom", "unknown": ""}},
		{"MIGRATE", map[string]string{"destination": "192.0.2.77", "copy_storage": "true"}, map[string]string{"dest": "192.0.2.77", "copy_storage": "true", "mode": "live"}},
		{"OFFLINE_MIGRATE", map[string]string{"destination": "192.0.2.77", "new_vm_name": "copy", "discard_snapshots": "true"}, map[string]string{"dest": "192.0.2.77", "new_vm_name": "copy", "discard_snapshots": "true", "mode": "offline"}},
	} {
		s, u := migrationFixture(t)
		s.roles["migration-role"].Permissions = []string{models.PermVMSnapshot, models.PermVMEdit, models.PermVMMigrate}
		s.hosts["source"].AgentPort = 1 // nothing answers there
		migrationRequest(s, u, models.APICommandRequest{HostID: "source", VMUUID: "fixture-uuid", Action: tc.action, RequestID: "audit-params", Params: tc.params})
		events, _ := s.GetAuditEvents(AuditFilter{Resource: "vm/fixture-uuid"})
		var detail map[string]string
		for _, e := range events {
			if e.Detail["request_id"] == "audit-params" {
				detail = e.Detail
			}
		}
		for key, want := range tc.want {
			if detail[key] != want {
				t.Errorf("%s: %s=%q, want %q (%v)", tc.action, key, detail[key], want, detail)
			}
		}
	}
}

// Agents refuse some requests in plain text. The answer says it is JSON.
func TestCommandRefusalInPlainTextBecomesJSON(t *testing.T) {
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "target binding failed: synthetic", http.StatusConflict)
	}))
	defer agent.Close()
	s, u := migrationFixture(t)
	u.RoleIDs = []string{"role_admin"}
	_, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
	s.hosts["source"].IP = "127.0.0.1"
	s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
	w := migrationRequest(s, u, models.APICommandRequest{RequestID: "plain", Action: "START", HostID: "source", VMUUID: "fixture-uuid", VMName: "fixture-vm"})
	var answer struct{ Error string }
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusConflict || answer.Error != "target binding failed: synthetic" {
		t.Errorf("%d %q %v", w.Code, w.Body, err)
	}
}

// A client repeats a command with the same request ID because it does not know
// what became of it. If the agent cannot be reached just then, that says nothing
// about the first attempt, which may be at work or have ended meanwhile.
func TestRetryThatCannotReachTheAgentLeavesTheCommandAlone(t *testing.T) {
	s, u := migrationFixture(t)
	s.roles["migration-role"].Permissions = []string{models.PermVMLifecycle}
	begun, finish := make(chan struct{}), make(chan struct{})
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(begun)
		<-finish
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "stopped"})
	}))
	defer agent.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
	agentPort, _ := strconv.Atoi(port)
	setPort := func(n int) { s.mu.Lock(); s.hosts["source"].AgentPort = n; s.mu.Unlock() }
	setPort(agentPort)
	req := models.APICommandRequest{HostID: "source", VMUUID: "fixture-uuid", Action: "STOP", RequestID: "retried"}
	first := make(chan int)
	go func() { first <- migrationRequest(s, u, req).Code }()
	<-begun

	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	setPort(closed.Addr().(*net.TCPAddr).Port)
	closed.Close()
	if w := migrationRequest(s, u, req); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "first attempt") {
		t.Errorf("the retry got %d %s", w.Code, w.Body)
	}
	if e := s.commandLog.snapshot()["retried"]; e == nil || e.Outcome != "pending" {
		t.Errorf("after the retry the command is recorded as %+v", e)
	}
	other := req
	other.RequestID, other.Action = "other", "START"
	if w := migrationRequest(s, u, other); w.Code != http.StatusConflict {
		t.Errorf("while the first is at work another command got %d %s", w.Code, w.Body)
	}
	close(finish)
	if code := <-first; code != http.StatusOK {
		t.Errorf("the first attempt got %d", code)
	}
	if e := s.commandLog.snapshot()["retried"]; e == nil || e.Outcome != "success" {
		t.Errorf("at the end the command is recorded as %+v", e)
	}
}
