package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

// A cancelled migration ends when the agent says so, and not before: libvirt
// can have finished it, and an older agent cannot cancel a live one.
func TestCancelledMigrationEndsWithTheAgent(t *testing.T) {
	for label, c := range map[string]struct {
		mode   string
		code   int
		answer string
		want   int
		phase  string
	}{
		"live":            {"live", 200, `{"status":"cancelling","offline":false}`, 200, "cancelling"},
		"offline":         {"offline", 200, `{"status":"cancelling","offline":true}`, 200, "cancelling"},
		"live, old agent": {"live", 200, `{"status":"cancelling","offline":true}`, 409, "transfer"},
		"refused":         {"live", 409, `{"error":"no job is active"}`, 409, "transfer"},
	} {
		t.Run(label, func(t *testing.T) {
			s, _ := migrationFixture(t)
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.code)
				_, _ = w.Write([]byte(c.answer))
			}))
			defer agent.Close()
			_, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
			s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
			s.AddMigration(&models.MigrationRecord{ID: "m", VMName: "web", SourceHost: "source", Mode: c.mode, Status: "running", Phase: "transfer"})
			w := httptest.NewRecorder()
			handleCancelMigration(s)(w, httptest.NewRequest(http.MethodPost, "/api/migrations/cancel?id=m", nil))
			if m := s.GetMigrations()[0]; w.Code != c.want || m.Status != "running" || m.Phase != c.phase {
				t.Errorf("%d %s; the record is %s, phase %s", w.Code, w.Body, m.Status, m.Phase)
			}
			if label == "refused" && !strings.Contains(w.Body.String(), `"no job is active"`) {
				t.Errorf("answer %s", w.Body)
			}
		})
	}
}

// The agent goes on when the server is restarted, so what began must be in
// the data file at once and not only when the timer saves it.
func TestRestartKeepsAMigrationThatJustBegan(t *testing.T) {
	saved := func(s *Store) (migrations, commands string) {
		s.saveWG.Wait()
		d, err := s.backend.Load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if d == nil {
			return "", ""
		}
		for _, m := range d.Migrations {
			migrations += m.ID + " " + m.Status + ","
		}
		for _, e := range d.CommandLog {
			commands += e.Action + ","
		}
		return migrations, commands
	}
	file := func(s *Store) {
		s.saveWG.Wait()
		s.backend = NewJSONBackend(filepath.Join(t.TempDir(), "data.json"))
	}
	s := newTestStore(t)
	file(s)
	rec := &models.MigrationRecord{ID: "a", VMName: "web", SourceHost: "hv1", DestHost: "hv2", Status: "running"}
	if err := s.startMigration(rec); err != nil {
		t.Fatal(err)
	}
	if got, _ := saved(s); got != "a running," {
		t.Errorf("after the start: %q", got)
	}
	s.FinalizeMigration(rec, "complete", "")
	if got, _ := saved(s); got != "a complete," {
		t.Errorf("after the end: %q", got)
	}
	s.AddMigration(&models.MigrationRecord{ID: "b", VMName: "db", SourceHost: "hv1", DestHost: "hv2", Status: "running"})
	if got, _ := saved(s); got != "a complete,b running," {
		t.Errorf("after the start of a drain: %q", got)
	}

	// A command is in the file while the agent still works on it.
	// The first command creates the secret of the cluster and saves that.
	s, _, command := lockFixture(t)
	command("0", "source", "fixture-uuid", "STOP")
	file(s)
	before := ""
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, before = saved(s)
		_, _ = w.Write([]byte(`{"success":true,"message":"done"}`))
	}))
	defer agent.Close()
	_, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
	s.mu.Lock()
	s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
	s.mu.Unlock()
	if w := command("1", "source", "fixture-uuid", "START"); w.Code != http.StatusOK || !strings.Contains(before, "START") {
		t.Errorf("%d %s, in the file during the command: %q", w.Code, w.Body, before)
	}
}

func TestMigrationRecordsAreReadWhileTheyChange(t *testing.T) {
	s := newTestStore(t)
	rec := &models.MigrationRecord{ID: "m", VMName: "web", SourceHost: "a", Status: "running"}
	s.AddMigration(rec)
	s.GetMigrations()[0].Status = "complete"
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 200 {
			s.UpdateMigrationProgress(rec, "transfer", i, strconv.Itoa(i))
		}
	}()
	for range 200 {
		handleGetMigrations(s)(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/migrations", nil))
	}
	<-done
	if m := s.GetMigrations()[0]; m.Status != "running" || m.Progress != 199 {
		t.Errorf("%+v", m)
	}
	// A report that arrives after the end changes nothing.
	s.FinalizeMigration(rec, "complete", "arrived")
	s.UpdateMigrationProgress(rec, "transfer", 50, "late")
	if m := s.GetMigrations()[0]; m.Phase != "complete" || m.Progress != 100 || m.Detail != "arrived" {
		t.Errorf("after the end: %+v", m)
	}
}
