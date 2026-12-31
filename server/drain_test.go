package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// drainFixture is a host with three running VMs. Its agent passes each
// migration to command, and answers status as the state of the last one.
func drainFixture(t *testing.T, command func(w http.ResponseWriter, vm string), status func() string) *Store {
	t.Helper()
	interval, grace, wait := strandedPollInterval, strandedArrivalGrace, drainWait
	strandedPollInterval, strandedArrivalGrace, drainWait = time.Millisecond, 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() { strandedPollInterval, strandedArrivalGrace, drainWait = interval, grace, wait })
	s := newTestStore(t)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/migrate-status" {
			_, _ = w.Write([]byte(status()))
			return
		}
		var req models.CommandRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		command(w, req.VMName)
	}))
	t.Cleanup(agent.Close)
	host, portText, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	s.mu.Lock()
	s.hosts["source"] = &models.Host{ID: "source", IP: host, AgentPort: port, Status: models.HostOnline, LastSeen: time.Now()}
	s.hosts["target"] = &models.Host{ID: "target", IP: "192.0.2.9", Status: models.HostOnline, LastSeen: time.Now()}
	for _, name := range []string{"a", "b", "c"} {
		s.vms["source"] = append(s.vms["source"], &models.VM{UUID: "uuid-" + name, Name: name, HostID: "source", State: models.VMRunning})
	}
	s.mu.Unlock()
	return s
}

func drainRecords(s *Store) (out []string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.migrations {
		out = append(out, m.VMName+" "+m.Status)
	}
	return out
}

func runDrain(t *testing.T, ctx context.Context, s *Store, wanted func() bool) string {
	t.Helper()
	done := make(chan struct{})
	go func() { drainHost(ctx, s, "source", "live", wanted); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the drain does not end")
	}
	return strings.Join(drainRecords(s), ", ")
}

func moved(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"success":true,"message":"ok"}`)) }

func TestDrainEndsWithMaintenance(t *testing.T) {
	var s *Store
	s = drainFixture(t, func(w http.ResponseWriter, vm string) {
		if vm == "b" {
			_ = s.SetHostMaintenance("source", false, "", "")
		}
		moved(w)
	}, nil)
	_ = s.SetHostMaintenance("source", true, "", "")
	if got := runDrain(t, t.Context(), s, s.beginDrain("source")); got != "a complete, b complete" {
		t.Errorf("records: %s", got)
	}
}

func TestDrainGivesWayToALaterOne(t *testing.T) {
	var s *Store
	s = drainFixture(t, func(w http.ResponseWriter, vm string) {
		s.beginDrain("source")
		moved(w)
	}, nil)
	if got := runDrain(t, t.Context(), s, s.beginDrain("source")); got != "a complete" {
		t.Errorf("records: %s", got)
	}
}

// The agent finishes what it began, and nothing was sent for the other VMs.
func TestDrainWhileTheServerStops(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	release := make(chan struct{})
	s := drainFixture(t, func(http.ResponseWriter, string) { stop(); <-release }, nil)
	defer close(release)
	if got := runDrain(t, ctx, s, s.beginDrain("source")); got != "a running" {
		t.Errorf("records: %s", got)
	}
}

func TestDrainWaitsForAMigrationOfTheHost(t *testing.T) {
	var s *Store
	other := &models.MigrationRecord{ID: "other", VMName: "b", SourceHost: "source", DestHost: "target", Status: "running"}
	s = drainFixture(t, func(w http.ResponseWriter, vm string) {
		if s.migrationRunning(other) {
			t.Errorf("%s was sent during another migration", vm)
		}
		moved(w)
	}, nil)
	s.AddMigration(other)
	go func() {
		time.Sleep(50 * time.Millisecond)
		s.mu.Lock()
		s.vms["source"] = append([]*models.VM{s.vms["source"][0]}, s.vms["source"][2]) // b is gone
		s.mu.Unlock()
		s.FinalizeMigration(other, "complete", "")
	}()
	if got := runDrain(t, t.Context(), s, s.beginDrain("source")); got != "b complete, a complete, c complete" {
		t.Errorf("records: %s", got)
	}
}

// A migration outlives the connection that asked for it.
func TestLiveMigrationIsFollowedWhenTheAnswerIsLost(t *testing.T) {
	for _, way := range []string{"request", "drain"} {
		t.Run(way, func(t *testing.T) {
			var s *Store
			polls := 0
			s = drainFixture(t, func(w http.ResponseWriter, _ string) {
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
			}, func() string {
				s.mu.Lock()
				defer s.mu.Unlock()
				id, status := s.migrations[0].ID, s.migrations[0].Status
				if status != "running" {
					t.Errorf("record is %s while the VM moves", status)
				}
				if polls++; polls < 5 {
					return `{"active":true,"migration_id":"` + id + `","vm_name":"a","phase":"live-migrate"}`
				}
				// The destination sees the VM one poll before the source
				// reports its departure. Neither event alone is sufficient.
				now := time.Now()
				s.inventoryReceived = map[string]time.Time{"source": now, "target": now}
				if polls >= 6 {
					s.vms["source"] = nil
				}
				s.vms["target"] = []*models.VM{{UUID: "uuid-a", Name: "a", HostID: "target", State: models.VMRunning}}
				return `{"active":false}`
			})
			s.mu.Lock()
			s.vms["source"] = s.vms["source"][:1]
			s.mu.Unlock()
			defer func() {
				s.mu.RLock()
				defer s.mu.RUnlock()
				if polls < 6 {
					t.Error("confirmed migration while the source still reported the VM")
				}
			}()
			if way == "drain" {
				if got := runDrain(t, t.Context(), s, s.beginDrain("source")); got != "a complete" {
					t.Errorf("records: %s", got)
				}
				return
			}
			body := `{"action":"MIGRATE","host_id":"source","vm_uuid":"uuid-a","vm_name":"a","params":{"destination":"192.0.2.9"}}`
			r := httptest.NewRequest(http.MethodPost, "/api/command", strings.NewReader(body))
			r = r.WithContext(context.WithValue(r.Context(), userCtxKey, &models.User{ID: "u1", RoleIDs: []string{"role_admin"}, Enabled: true}))
			w := httptest.NewRecorder()
			handleCommand(s)(w, r)
			if w.Code != http.StatusBadGateway {
				t.Fatal(w.Code, w.Body)
			}
			for i := 0; i < 500 && strings.Join(drainRecords(s), "") == "a running"; i++ {
				time.Sleep(10 * time.Millisecond)
			}
			if got := strings.Join(drainRecords(s), ", "); got != "a complete" {
				t.Errorf("records: %s", got)
			}
		})
	}
}

func TestMigrationThatWasNeverSentFailsAtOnce(t *testing.T) {
	s := drainFixture(t, nil, nil)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	s.hosts["source"].AgentPort = l.Addr().(*net.TCPAddr).Port
	l.Close()
	if err := drainOneVM(t.Context(), s, "source", s.vms["source"][0], s.hosts["target"], "live"); err == nil {
		t.Error("no error")
	}
	if got := drainRecords(s)[0]; got != "a failed" {
		t.Error(got)
	}
}

// A drain migrates every VM, so what stops a migration has to stop it, too.
func TestDrainNeedsWhatAMigrationNeeds(t *testing.T) {
	s := drainFixture(t, func(w http.ResponseWriter, vm string) { t.Errorf("%s was migrated", vm); moved(w) }, func() string { return `{}` })
	role := &models.Role{ID: "hosts", Name: "hosts", Permissions: []string{models.PermHostManage}}
	if err := s.CreateRole(role); err != nil {
		t.Fatal(err)
	}
	set := func(roles ...string) {
		if err := s.UpdateUser("u1", func(u *models.User) error { u.RoleIDs = roles; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	enter := func(body string) int {
		session, err := s.CreateSession("u1", "test")
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/hosts/source/maintenance/enter", strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
		w := httptest.NewRecorder()
		authMiddleware(s, hostDetailRoute(s)).ServeHTTP(w, r)
		return w.Code
	}
	set(role.ID)
	if code := enter(`{"drain":true}`); code != http.StatusForbidden || s.IsHostInMaintenance("source") {
		t.Errorf("without vm.migrate: status %d, in maintenance: %v", code, s.IsHostInMaintenance("source"))
	}
	if code := enter(`{}`); code != http.StatusOK {
		t.Errorf("maintenance alone: status %d", code)
	}
	_ = s.SetHostMaintenance("source", false, "", "")

	set("role_admin")
	f := s.GetFeatures()
	f.DisableMigrations = true
	s.SetFeatures(f)
	if code := enter(`{"drain":true}`); code != http.StatusForbidden || s.IsHostInMaintenance("source") {
		t.Errorf("with migrations turned off: status %d, in maintenance: %v", code, s.IsHostInMaintenance("source"))
	}
	if got := runDrain(t, context.Background(), s, func() bool { return true }); got != "" {
		t.Errorf("a drain went on after migrations were turned off: %s", got)
	}
}
