package main

import (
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

// After a restart the server has only the record; the agent carries on.
func TestStrandedMigrationIsFollowedToItsEnd(t *testing.T) {
	const (
		running  = `{"active":true,"migration_id":"this","vm_name":"one","phase":"transfer","progress":40}`
		complete = `{"active":false,"migration_id":"this","vm_name":"one","phase":"complete"}`
		failed   = `{"active":false,"migration_id":"this","vm_name":"one","phase":"failed","error":"disk is full"}`
		idle     = `{"active":false,"phase":""}`
		other    = `{"active":true,"migration_id":"later","vm_name":"other","phase":"transfer"}`
	)
	for name, c := range map[string]struct {
		first, then  string
		copyMeantime models.VMState // of the VM on the destination while it runs
		copyAfter    models.VMState
		status, want string
	}{
		"offline, complete":        {running, complete, "", "", "complete", ""},
		"offline, failed":          {running, failed, "", "", "failed", "disk is full"},
		"live, complete":           {running, idle, models.VMPaused, models.VMRunning, "complete", ""},
		"live, copy still running": {running, idle, models.VMRunning, models.VMRunning, "complete", ""},
		"live, failed":             {running, idle, models.VMPaused, models.VMPaused, "failed", "not on the destination"},
		"agent restarted":          {idle, idle, "", "", "failed", "not on the destination"},
		"another one began":        {running, other, "", models.VMStopped, "complete", ""},
	} {
		t.Run(name, func(t *testing.T) {
			interval, grace := strandedPollInterval, strandedArrivalGrace
			strandedPollInterval, strandedArrivalGrace = time.Millisecond, 50*time.Millisecond
			defer func() { strandedPollInterval, strandedArrivalGrace = interval, grace }()
			s, _, _ := affinityStore(t)
			onTarget := func(state models.VMState) {
				s.mu.Lock()
				defer s.mu.Unlock()
				now := time.Now()
				s.inventoryReceived = map[string]time.Time{"source": now, "target": now}
				s.vms["source"] = nil
				s.vms["target"] = nil
				if state != "" {
					s.vms["target"] = []*models.VM{{Name: "one", UUID: "uuid-1", HostID: "target", State: state}}
				}
			}
			var polls atomic.Int32
			const during = 20
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := polls.Add(1)
				if n == 1 {
					onTarget(c.copyMeantime)
				}
				if n < during {
					_, _ = w.Write([]byte(c.first))
					return
				}
				if n == during+3 { // the destination reports a little later
					onTarget(c.copyAfter)
				}
				_, _ = w.Write([]byte(c.then))
			}))
			defer agent.Close()
			_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
			s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
			onTarget(c.copyMeantime)
			mode := "offline"
			if strings.HasPrefix(name, "live,") {
				mode = "live"
			}
			s.AddMigration(&models.MigrationRecord{ID: "this", VMName: "one", VMUUID: "uuid-1", Mode: mode, SourceHost: "source", DestHost: "target", Status: "running", StartedAt: time.Now().Unix()})

			done := make(chan struct{})
			go func() { reconcileStrandedMigrations(s); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("still following the migration")
			}
			m := theMigration(t, s)
			if m.Status != c.status || !strings.Contains(m.Error, c.want) {
				t.Errorf("record is %s, %q", m.Status, m.Error)
			}
			if c.first == running && polls.Load() < during {
				t.Error("ended while the agent was still migrating")
			}
		})
	}
}

func TestStrandedMigrationWithoutItsAgent(t *testing.T) {
	for name, c := range map[string]struct {
		started, asked time.Duration // ago
		copy           models.VMState
		settled        bool
		status         string
	}{
		"recent":                 {time.Minute, time.Minute, "", false, "running"},
		"recent, copy is paused": {time.Minute, time.Minute, models.VMPaused, false, "running"},
		"VM has arrived":         {time.Minute, 0, models.VMRunning, true, "complete"},
		"long ago":               {2 * time.Hour, time.Minute, "", true, "failed"},
		// The server itself was down for long: the hosts report soon.
		"long ago, server just started": {2 * time.Hour, 5 * time.Second, "", false, "running"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := affinityStore(t)
			agent := httptest.NewServer(http.NotFoundHandler())
			_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
			agent.Close()
			s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
			begun := time.Now().Add(-c.asked)
			now := time.Now()
			s.inventoryReceived = map[string]time.Time{"source": now, "target": now}
			s.vms["source"] = nil
			if c.copy != "" {
				s.vms["target"] = []*models.VM{{Name: "one", UUID: "uuid-1", HostID: "target", State: c.copy}}
			}
			rec := &models.MigrationRecord{ID: "this", VMName: "one", VMUUID: "uuid-1", Mode: "live", SourceHost: "source", DestHost: "target", Status: "running", StartedAt: time.Now().Add(-c.started).Unix()}
			s.AddMigration(rec)
			if got := settleStrandedMigration(s, rec, begun, map[string]time.Time{}); got != c.settled || theMigration(t, s).Status != c.status {
				t.Errorf("settled %v, record is %s", got, theMigration(t, s).Status)
			}
		})
	}
}
