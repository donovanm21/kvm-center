package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"kvm-center/internal/models"
)

// A migration that the server refuses never reached the agent, so it must not
// lock its VM until the stranded-command sweep.
func TestRefusedMigrationDoesNotLockItsVM(t *testing.T) {
	for name, refuse := range map[string]func(*Store) (undo func()){
		"destination in maintenance": func(s *Store) func() {
			_ = s.SetHostMaintenance("dest", true, "test", "patching")
			return func() { _ = s.SetHostMaintenance("dest", false, "test", "") }
		},
		"source busy": func(s *Store) func() {
			rec := &models.MigrationRecord{ID: "other", VMName: "other", SourceHost: "source", Status: "running"}
			s.AddMigration(rec)
			return func() { s.FinalizeMigration(rec, "complete", "") }
		},
		"destination busy": func(s *Store) func() {
			rec := &models.MigrationRecord{ID: "other", VMName: "other", SourceHost: "third", DestHost: "dest", Status: "running"}
			s.AddMigration(rec)
			return func() { s.FinalizeMigration(rec, "complete", "") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, u := migrationFixture(t)
			var calls atomic.Int32
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/command" {
					calls.Add(1)
				}
				_, _ = w.Write([]byte(`{"success":true,"message":"done"}`))
			}))
			defer agent.Close()
			_, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
			s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
			s.hosts["dest"] = &models.Host{ID: "dest", IP: "192.0.2.2", Status: models.HostOnline}
			undo := refuse(s)
			request := func(id string) *httptest.ResponseRecorder {
				return migrationRequest(s, u, models.APICommandRequest{RequestID: id, HostID: "source", VMUUID: "fixture-uuid", VMName: "fixture-vm",
					Action: "MIGRATE", Params: map[string]string{"destination": "192.0.2.2"}})
			}

			first := request("first")
			if first.Code != http.StatusConflict || calls.Load() != 0 {
				t.Fatalf("not refused: %d %s, %d agent calls", first.Code, first.Body, calls.Load())
			}
			entry := s.commandLog.List(0)[0]
			if entry.Outcome != "failed" || entry.Message == "" || !strings.Contains(first.Body.String(), entry.Message) {
				t.Errorf("log entry %s %q, response %s", entry.Outcome, entry.Message, first.Body)
			}
			undo()
			if w := request("second"); w.Code != http.StatusOK || calls.Load() != 1 {
				t.Errorf("the next command: %d %s, %d agent calls", w.Code, w.Body, calls.Load())
			}
		})
	}
}

// The VM name and the request ID reach the agent as they are.
func TestCancellationsEscapeTheirTarget(t *testing.T) {
	s, _ := migrationFixture(t)
	var got []string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+" "+r.URL.Query().Get("vm")+r.URL.Query().Get("request_id"))
		_, _ = w.Write([]byte(`{}`))
	}))
	defer agent.Close()
	_, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
	s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
	s.AddMigration(&models.MigrationRecord{ID: "m", VMName: "a&b #1", SourceHost: "source", Status: "running"})
	s.commandLog.Record(&models.CommandLogEntry{RequestID: "r&s #2", HostID: "source", Outcome: "pending"})
	handleCancelMigration(s)(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/migrations/cancel?id=m", nil))
	handleCommandCancel(s)(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/command/cancel?request_id=r%26s+%232", nil))
	if want := "/cancel-migrate a&b #1, /command/cancel r&s #2"; strings.Join(got, ", ") != want {
		t.Errorf("agent was asked for %q, want %q", got, want)
	}
}
