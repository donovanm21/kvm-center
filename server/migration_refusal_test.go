package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// refusingAgent is an agent whose last migration was of another run of the same
// VM, and that refuses the new one.
func refusingAgent(t *testing.T, s *Store, status int, answer, lastMigration string) {
	t.Helper()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/migrate-status" {
			_, _ = w.Write([]byte(lastMigration))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(agent.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
	s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
}

func theMigration(t *testing.T, s *Store) models.MigrationRecord {
	t.Helper()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.migrations) != 1 {
		t.Fatalf("%d migration records", len(s.migrations))
	}
	return *s.migrations[0]
}

// A refused migration must not keep its two hosts from migrating other VMs.
func TestRefusedOfflineMigrationEndsAtOnce(t *testing.T) {
	for name, c := range map[string]struct {
		status       int
		answer, want string
	}{
		"by status": {409, "target binding failed", "target binding failed"},
		"by answer": {200, `{"success":false,"message":"destination rejected migration grant"}`, "destination rejected migration grant"},
	} {
		for last, report := range map[string]string{
			"other VM": `{"active":false,"migration_id":"earlier","vm_name":"other","phase":"complete"}`,
			"same VM":  `{"active":false,"migration_id":"earlier","vm_name":"one","phase":"complete"}`,
		} {
			for _, way := range []string{"request", "drain"} {
				t.Run(name+"/"+last+"/"+way, func(t *testing.T) {
					s, u, _ := affinityStore(t)
					refusingAgent(t, s, c.status, c.answer, report)
					if way == "request" {
						req := affinityRequest(s.hosts["target"].IP)
						req.Action = "OFFLINE_MIGRATE"
						migrationRequest(s, u, req)
					} else {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						defer cancel()
						done := make(chan error, 1)
						go func() { done <- drainOneVM(ctx, s, "source", s.vms["source"][0], s.hosts["target"], "offline") }()
						select {
						case err := <-done:
							if err == nil || err.Error() != c.want {
								t.Errorf("drain got %v", err)
							}
						case <-time.After(4 * time.Second):
							t.Fatal("the drain still waits for a migration that was refused")
						}
					}
					if got := theMigration(t, s).VMUUID; got != affinityRequest("").VMUUID {
						t.Errorf("lost VM identity: %q", got)
					}
					if m := theMigration(t, s); m.Status != "failed" || m.Error != c.want {
						t.Errorf("record is %s, %q", m.Status, m.Error)
					}
				})
			}
		}
	}
}

func pollFor(t *testing.T, report func(n int32) string) models.MigrationRecord {
	t.Helper()
	s, _, _ := affinityStore(t)
	var n atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(report(n.Add(1))))
	}))
	defer agent.Close()
	rec := &models.MigrationRecord{ID: "this", VMName: "one", SourceHost: "source", DestHost: "target", Mode: "offline", Status: "running"}
	s.AddMigration(rec)
	pollMigrationStatusEvery(s, rec, strings.TrimPrefix(agent.URL, "http://"), time.Millisecond, 100*time.Millisecond, 200*time.Millisecond)
	return theMigration(t, s)
}

func TestMigrationPollerWaitsForItsOwnMigration(t *testing.T) {
	m := pollFor(t, func(n int32) string {
		switch {
		case n < 4: // the agent has not begun yet
			return `{"active":false,"migration_id":"earlier","vm_name":"one","phase":"failed","error":"old error"}`
		case n < 8:
			return `{"active":true,"migration_id":"this","vm_name":"one","phase":"transfer"}`
		}
		return `{"active":false,"migration_id":"this","vm_name":"one","phase":"complete"}`
	})
	if m.Status != "complete" {
		t.Errorf("record is %s, %q", m.Status, m.Error)
	}
}

func TestMigrationPollerGivesUp(t *testing.T) {
	const other = `{"active":true,"migration_id":"later","vm_name":"other","phase":"transfer"}`
	m := pollFor(t, func(int32) string { return other })
	if m.Status != "failed" || !strings.Contains(m.Error, "did not start") {
		t.Errorf("never started: %s, %q", m.Status, m.Error)
	}
	m = pollFor(t, func(n int32) string {
		if n < 4 {
			return `{"active":true,"migration_id":"this","vm_name":"one","phase":"transfer"}`
		}
		return other
	})
	if m.Status != "failed" || !strings.Contains(m.Error, "check on which host") {
		t.Errorf("no longer reported: %s, %q", m.Status, m.Error)
	}
}

// A copy can take hours. Only an agent that is silent ends the wait.
func TestMigrationPollerHasNoLimitForTheCopy(t *testing.T) {
	const active = `{"active":true,"migration_id":"this","vm_name":"one","phase":"transfer"}`
	started := time.Now()
	m := pollFor(t, func(int32) string {
		if time.Since(started) < 600*time.Millisecond {
			return active
		}
		return `{"active":false,"migration_id":"this","vm_name":"one","phase":"complete"}`
	})
	if m.Status != "complete" {
		t.Errorf("record is %s, %q", m.Status, m.Error)
	}
	m = pollFor(t, func(n int32) string {
		if n < 4 {
			return active
		}
		return "command authentication failed"
	})
	if m.Status != "failed" || !strings.Contains(m.Error, "cannot be reached; check on which host") {
		t.Errorf("silent agent: %s, %q", m.Status, m.Error)
	}
}

// Agents that do not report an ID.
func TestMigrationPollerKnowsOldAgents(t *testing.T) {
	if m := pollFor(t, func(int32) string { return `{"active":false,"vm_name":"one","phase":"complete"}` }); m.Status != "complete" {
		t.Errorf("record is %s, %q", m.Status, m.Error)
	}
}

// The record of a live migration has the agent's own words, not its JSON.
func TestLiveMigrationRecordHasTheAgentsMessage(t *testing.T) {
	for name, c := range map[string]struct {
		status               int
		answer, want, detail string
	}{
		"failed":           {500, `{"success":false,"message":"The destination has no storage pool"}`, "failed", "The destination has no storage pool"},
		"failed, with 200": {200, `{"success":false,"message":"no space left"}`, "failed", "no space left"},
		"complete":         {200, `{"success":true,"message":"live migration completed; the old disk files are still on the source host"}`, "complete", "live migration completed; the old disk files are still on the source host"},
	} {
		for _, way := range []string{"request", "drain"} {
			t.Run(name+"/"+way, func(t *testing.T) {
				s, u, _ := affinityStore(t)
				refusingAgent(t, s, c.status, c.answer, `{"active":false}`)
				if way == "request" {
					migrationRequest(s, u, affinityRequest(s.hosts["target"].IP))
				} else {
					_ = drainOneVM(context.Background(), s, "source", s.vms["source"][0], s.hosts["target"], "live")
				}
				if m := theMigration(t, s); m.Status != c.want || m.Detail != c.detail {
					t.Errorf("record is %s, %q", m.Status, m.Detail)
				}
			})
		}
	}
}
