package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func pendingEntry(id, host, uuid, name string) *models.CommandLogEntry {
	return &models.CommandLogEntry{RequestID: id, Action: "MIGRATE", HostID: host, VMUUID: uuid, VMName: name, Outcome: "pending", SubmittedAt: time.Now()}
}

func TestObjectLock(t *testing.T) {
	for label, c := range map[string]struct {
		first, second *models.CommandLogEntry
		conflict      bool
	}{
		"same UUID":                       {pendingEntry("1", "a", "uuid-1", "web"), pendingEntry("2", "a", "UUID-1", "other"), true},
		"same UUID on another host":       {pendingEntry("1", "a", "uuid-1", "web"), pendingEntry("2", "b", "uuid-1", "web"), true},
		"name without UUID":               {pendingEntry("1", "a", "", "web"), pendingEntry("2", "a", "uuid-1", "web"), true},
		"another VM":                      {pendingEntry("1", "a", "uuid-1", "web"), pendingEntry("2", "a", "uuid-2", "db"), false},
		"same name, another VM":           {pendingEntry("1", "a", "uuid-1", "web"), pendingEntry("2", "b", "uuid-2", "web"), false},
		"same name, another host":         {pendingEntry("1", "a", "", "web"), pendingEntry("2", "b", "", "web"), false},
		"no VM at all":                    {pendingEntry("1", "a", "", ""), pendingEntry("2", "a", "", ""), false},
		"the same request sent once more": {pendingEntry("1", "a", "uuid-1", "web"), pendingEntry("1", "a", "uuid-1", "web"), false},
	} {
		t.Run(label, func(t *testing.T) {
			l := NewCommandLog()
			if _, _, conflict := l.Admit(c.first); conflict != nil {
				t.Fatalf("conflict in an empty log: %+v", conflict)
			}
			_, _, conflict := l.Admit(c.second)
			if (conflict != nil) != c.conflict || conflict != nil && conflict.RequestID != "1" {
				t.Errorf("conflict %+v, want one: %v", conflict, c.conflict)
			}
			want := 2
			if c.conflict || c.first.RequestID == c.second.RequestID {
				want = 1
			}
			if got := len(l.List(0)); got != want {
				t.Errorf("%d entries, want %d", got, want)
			}
		})
	}
}

func TestObjectLockEndsWithTheCommand(t *testing.T) {
	l := NewCommandLog()
	l.Admit(pendingEntry("1", "a", "uuid-1", "web"))
	l.Update("1", "success", "ok", 200, false)
	if _, _, conflict := l.Admit(pendingEntry("2", "a", "uuid-1", "web")); conflict != nil {
		t.Errorf("conflict with a finished command: %+v", conflict)
	}
}

// lockFixture is migrationFixture with an agent that counts its commands, and
// a second host with that agent.
func lockFixture(t *testing.T) (*Store, *atomic.Int32, func(id, host, uuid, action string) *httptest.ResponseRecorder) {
	t.Helper()
	s, u := migrationFixture(t)
	s.roles["migration-role"].Permissions = []string{"vm.lifecycle", "vm.snapshot", "vm.edit", "vm.delete", "vm.migrate"}
	var calls atomic.Int32
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/command" {
			calls.Add(1)
			time.Sleep(20 * time.Millisecond)
		}
		_, _ = w.Write([]byte(`{"success":true,"message":"done"}`))
	}))
	t.Cleanup(agent.Close)
	_, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
	s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
	s.hosts["dest"] = &models.Host{ID: "dest", IP: "127.0.0.1", AgentPort: s.hosts["source"].AgentPort, Status: models.HostOnline, LastSeen: time.Now()}
	s.vms["dest"] = []*models.VM{{UUID: "namesake", Name: "fixture-vm2", HostID: "dest", State: models.VMRunning}}
	return s, &calls, func(id, host, uuid, action string) *httptest.ResponseRecorder {
		name := "fixture-vm"
		if uuid == "namesake" {
			name = "fixture-vm2"
		}
		params := map[string]string{}
		if strings.HasSuffix(action, "MIGRATE") {
			params["destination"] = "192.0.2.2"
		}
		return migrationRequest(s, u, models.APICommandRequest{RequestID: id, HostID: host, VMUUID: uuid, VMName: name, Action: action, Params: params})
	}
}

// The agent answers an offline migration when it begins. The VM has to stay
// as it is until the end: its disk is copied, and then removed.
func TestNoCommandForAVMThatIsBeingMigrated(t *testing.T) {
	s, calls, command := lockFixture(t)
	if w := command("before", "source", "fixture-uuid", "START"); w.Code != http.StatusOK {
		t.Fatalf("without a migration: %d %s", w.Code, w.Body)
	}
	rec := &models.MigrationRecord{ID: "m", VMName: "fixture-vm", SourceHost: "source", DestHost: "dest", Status: "running", Phase: "convert"}
	s.AddMigration(rec)
	sent := calls.Load()
	for _, action := range []string{"START", "SNAPSHOT", "EDIT_VM", "DELETE_VM", "OFFLINE_MIGRATE"} {
		for _, host := range []string{"source", "dest"} {
			w := command(action+host, host, "fixture-uuid", action)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "being migrated") {
				t.Errorf("%s on %s: %d %s", action, host, w.Code, w.Body)
			}
		}
	}
	if calls.Load() != sent {
		t.Errorf("the agent got %d commands", calls.Load()-sent)
	}
	if w := command("before", "source", "fixture-uuid", "START"); w.Code != http.StatusOK || calls.Load() != sent {
		t.Errorf("the answer of an earlier command: %d %s", w.Code, w.Body)
	}
	if w := command("other", "dest", "namesake", "START"); w.Code != http.StatusOK {
		t.Errorf("another VM: %d %s", w.Code, w.Body)
	}
	s.FinalizeMigration(rec, "failed", "synthetic")
	if w := command("after", "source", "fixture-uuid", "START"); w.Code != http.StatusOK {
		t.Errorf("after the migration: %d %s", w.Code, w.Body)
	}
}

// together calls f n times at the same moment.
func together(n int, f func(i int)) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			f(i)
		}()
	}
	close(start)
	wg.Wait()
}

func TestOnlyOneOfTheCommandsThatArriveTogether(t *testing.T) {
	_, calls, command := lockFixture(t)
	var accepted atomic.Int32
	together(20, func(i int) {
		if w := command(fmt.Sprint("r", i), "source", "fixture-uuid", "STOP"); w.Code == http.StatusOK {
			accepted.Add(1)
		}
	})
	// The first one may have ended before the last one arrived.
	if accepted.Load() != calls.Load() || calls.Load() == 0 || calls.Load() > 3 {
		t.Errorf("%d accepted, %d reached the agent", accepted.Load(), calls.Load())
	}
}

func TestObjectLockAdmitsOneOfMany(t *testing.T) {
	l := NewCommandLog()
	var admitted atomic.Int32
	together(200, func(i int) {
		if _, _, conflict := l.Admit(pendingEntry(fmt.Sprint(i), "a", "uuid-1", "web")); conflict == nil {
			admitted.Add(1)
		}
	})
	if admitted.Load() != 1 {
		t.Errorf("%d of 200 were admitted", admitted.Load())
	}
}

func TestOnlyOneMigrationPerHostStarts(t *testing.T) {
	s := newTestStore(t)
	var started atomic.Int32
	together(200, func(i int) {
		if s.startMigration(&models.MigrationRecord{ID: fmt.Sprint(i), VMName: fmt.Sprint("vm", i), SourceHost: "source", DestHost: "dest", Status: "running"}) == nil {
			started.Add(1)
		}
	})
	if started.Load() != 1 || len(s.GetMigrations()) != 1 {
		t.Errorf("%d started, %d recorded", started.Load(), len(s.GetMigrations()))
	}
}

func TestDrainLeavesAVMWithAPendingCommand(t *testing.T) {
	var got []string
	s := drainFixture(t, func(w http.ResponseWriter, vm string) { got = append(got, vm); moved(w) }, nil)
	s.commandLog.Admit(pendingEntry("1", "source", "uuid-b", "b"))
	_ = s.SetHostMaintenance("source", true, "", "")
	runDrain(t, t.Context(), s, s.beginDrain("source"))
	if strings.Join(got, ",") != "a,c" {
		t.Errorf("migrated: %v", got)
	}
}

func TestSnapshotPolicyAndTheAgentsRefusal(t *testing.T) {
	var actions []string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req models.CommandRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		actions = append(actions, req.Action)
		_, _ = w.Write([]byte(`{"success":false,"message":"no space left"}`))
	}))
	defer agent.Close()
	ip, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
	s := newTestStore(t)
	s.hosts["hv"] = &models.Host{ID: "hv", IP: ip, Status: models.HostOnline}
	s.hosts["hv"].AgentPort, _ = strconv.Atoi(port)
	s.vms["hv"] = []*models.VM{{UUID: "u", Name: "web", HostID: "hv", State: models.VMRunning}}
	p := &models.SnapshotPolicy{ID: "p", VMUUIDs: []string{"u"}}
	s.snapshotPolicies["p"] = p

	s.runOneSnapshotPolicy(t.Context(), p, time.Now())
	if p.LastRunCount != 0 || !strings.Contains(p.LastRunError, "no space left") {
		t.Errorf("refused by the agent: %d snapshots, %q", p.LastRunCount, p.LastRunError)
	}
	s.AddMigration(&models.MigrationRecord{ID: "m", VMName: "web", SourceHost: "hv", DestHost: "other", Status: "running"})
	s.runOneSnapshotPolicy(t.Context(), p, time.Now())
	if len(actions) != 1 || !strings.Contains(p.LastRunError, "being migrated") {
		t.Errorf("during a migration: commands %v, %q", actions, p.LastRunError)
	}
}
