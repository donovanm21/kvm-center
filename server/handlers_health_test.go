package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// TestRollup_WorstOf: rollup returns the worst status across
// subsystems. Red dominates amber dominates green.
func TestRollup_WorstOf(t *testing.T) {
	cases := []struct {
		name string
		in   []SubsystemHealth
		want string
	}{
		{"all green", []SubsystemHealth{{Status: "green"}, {Status: "green"}}, "green"},
		{"one amber", []SubsystemHealth{{Status: "green"}, {Status: "amber"}, {Status: "green"}}, "amber"},
		{"red dominates", []SubsystemHealth{{Status: "amber"}, {Status: "red"}, {Status: "green"}}, "red"},
		{"empty", []SubsystemHealth{}, "green"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rollup(tc.in...); got != tc.want {
				t.Fatalf("rollup = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCheckHypervisors_OfflineTriggersRed: one offline host pushes
// the subsystem to red even when others are fine.
func TestCheckHypervisors_OfflineTriggersRed(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	s.hosts["h1"] = &models.Host{ID: "h1", Status: models.HostOnline, LastSeen: time.Now(), AgentVersion: Version}
	s.hosts["h2"] = &models.Host{ID: "h2", Status: models.HostOffline, LastSeen: time.Now().Add(-time.Hour), AgentVersion: Version}
	got := checkHypervisors(s)
	if got.Status != healthStatusRed {
		t.Fatalf("offline host produced %s, want red", got.Status)
	}
}

// TestCheckHypervisors_OutdatedAgentAmber: all online but one on
// an old version → amber.
func TestCheckHypervisors_OutdatedAgentAmber(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	s.hosts["h1"] = &models.Host{ID: "h1", Status: models.HostOnline, LastSeen: time.Now(), AgentVersion: Version}
	s.hosts["h2"] = &models.Host{ID: "h2", Status: models.HostOnline, LastSeen: time.Now(), AgentVersion: "v0.0.1"}
	got := checkHypervisors(s)
	if got.Status != healthStatusAmber {
		t.Fatalf("outdated agent produced %s, want amber", got.Status)
	}
}

// TestCheckCommandLog_UnknownAmber: an "unknown" entry flags amber.
func TestCheckCommandLog_UnknownAmber(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	s.commandLog.Record(&models.CommandLogEntry{RequestID: "stuck", Outcome: "unknown", SubmittedAt: time.Now()})
	s.commandLog.Record(&models.CommandLogEntry{RequestID: "ok", Outcome: "success", SubmittedAt: time.Now()})
	got := checkCommandLog(s)
	if got.Status != healthStatusAmber {
		t.Fatalf("unknown entry produced %s, want amber", got.Status)
	}
}

// TestHandleSystemHealth_CachesResponse: two back-to-back GETs
// return the same snapshot (proves the 15s cache works).
func TestHandleSystemHealth_CachesResponse(t *testing.T) {
	healthCache.mu.Lock()
	healthCache.value = nil
	healthCache.computedAt = time.Time{}
	healthCache.mu.Unlock()
	s := NewStore(t.TempDir() + "/data.json")
	handler := handleSystemHealth(s, nil, nil, nil)

	var h1 SystemHealth
	r1 := httptest.NewRecorder()
	handler(r1, httptest.NewRequest(http.MethodGet, "/api/admin/system-health", nil))
	if r1.Code != http.StatusOK {
		t.Fatalf("first call status %d", r1.Code)
	}
	_ = json.Unmarshal(r1.Body.Bytes(), &h1)

	var h2 SystemHealth
	r2 := httptest.NewRecorder()
	handler(r2, httptest.NewRequest(http.MethodGet, "/api/admin/system-health", nil))
	_ = json.Unmarshal(r2.Body.Bytes(), &h2)

	if !h1.GeneratedAt.Equal(h2.GeneratedAt) {
		t.Fatalf("cache missed between back-to-back calls: %s != %s", h1.GeneratedAt, h2.GeneratedAt)
	}
}

func TestProblemsListHostCertificatesThatRunOut(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	day := 24 * time.Hour
	for id, left := range map[string]time.Duration{"fine": 60 * day, "soon": 20 * day, "now": 3 * day, "over": -time.Hour, "revoked": day, "deleted": day} {
		if id != "deleted" {
			s.hosts[id] = &models.Host{ID: id, Status: models.HostOnline, LastSeen: now, AgentVersion: Version}
		}
		s.hypervisorCerts[id] = &models.HypervisorCert{HostID: id, NotAfter: now.Add(left)}
	}
	s.hypervisorCerts["revoked"].RevokedAt = now

	got := map[string]string{}
	for _, p := range computeProblems(s, nil, nil) {
		if strings.Contains(p.Summary, "ertificate expires") || strings.Contains(p.Summary, "certificate has expired") {
			got[strings.TrimPrefix(p.Resource, "host/")] = p.Severity
		}
	}
	if want := map[string]string{"soon": "amber", "now": "red", "over": "red"}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Agents report while the health page is computed. Go ends the process when
// a map is written while it is read, so the page must use the store's lock.
func TestHealthIsComputedWhileAgentsReport(t *testing.T) {
	store := newTestStore(t)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			store.mu.Lock()
			store.vms[fmt.Sprintf("hv%d", n%500)] = []*models.VM{{UUID: "u", SnapshotsBlockedReason: "pflash"}}
			store.mu.Unlock()
		}
	}()
	for range 2000 {
		computeSystemHealth(store, nil, nil, nil)
	}
	close(stop)
	<-done
	if h := checkSnapshots(store); h.Status != healthStatusAmber {
		t.Errorf("blocked VMs are not counted: %+v", h)
	}
}

// A copy may take many hours. It is a problem only when nobody reports on it.
func TestLongMigrationIsAProblemOnlyWithoutItsSourceHost(t *testing.T) {
	for _, tc := range []struct {
		name     string
		age      time.Duration
		lastSeen time.Duration
		want     string
	}{
		{"short", time.Hour, time.Hour, healthStatusGreen},
		{"long, the source reports", 6 * time.Hour, 0, healthStatusGreen},
		{"long, the source is silent", 6 * time.Hour, time.Hour, healthStatusRed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewStore(t.TempDir() + "/data.json")
			now := time.Now()
			s.hosts["h1"] = &models.Host{ID: "h1", Status: models.HostOnline, LastSeen: now.Add(-tc.lastSeen), AgentVersion: Version}
			s.migrations = []*models.MigrationRecord{{ID: "m", SourceHost: "h1", DestHost: "h2", Status: "running", StartedAt: now.Add(-tc.age).Unix()}}
			if got := checkMigrations(s); got.Status != tc.want {
				t.Errorf("status %s (%s), want %s", got.Status, got.Headline, tc.want)
			}
			listed := 0
			for _, p := range computeProblems(s, nil, nil) {
				if p.Source == "migrations" {
					listed++
				}
			}
			if (listed > 0) != (tc.want == healthStatusRed) {
				t.Errorf("%d problems listed", listed)
			}
		})
	}
}

func TestExpiredCertificateIsCalledExpired(t *testing.T) {
	now := time.Now()
	for left, want := range map[time.Duration]string{
		75 * time.Hour:  "expires in 3 days",
		-time.Minute:    "has expired",
		-75 * time.Hour: "has expired",
	} {
		if got := expiry(now.Add(left), now); got != want {
			t.Errorf("%s left: %q, want %q", left, got, want)
		}
	}
}

func TestOverallCountsTheListedProblems(t *testing.T) {
	now := time.Now()
	s := newTestStore(t)
	s.hosts["hv"] = &models.Host{ID: "hv", Status: models.HostOnline, LastSeen: now, AgentVersion: Version}
	overall := func() string { return computeSystemHealth(s, nil, nil, nil).Overall }
	if got := overall(); got != healthStatusGreen {
		t.Fatalf("without a problem: %s", got)
	}
	s.hypervisorCerts["hv"] = &models.HypervisorCert{HostID: "hv", NotAfter: now.Add(20 * 24 * time.Hour)}
	if got := overall(); got != healthStatusAmber {
		t.Errorf("certificate that expires soon: %s", got)
	}
	s.backupSchedule = &models.BackupSchedule{Enabled: true, LastRunErr: "disk full", LastRunAt: now}
	if got := overall(); got != healthStatusRed {
		t.Errorf("failed backup: %s", got)
	}
}

// New hosts have fewer samples than the others, and offline ones have old ones.
func TestFleetSeriesFollowsTime(t *testing.T) {
	store := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	add := func(id string, cpus int, cpu float64, running int, from, to time.Duration) {
		vms := []*models.VM{{UUID: id + "-off", State: models.VMStopped}}
		for i := range running {
			vms = append(vms, &models.VM{UUID: fmt.Sprintf("%s-%d", id, i), State: models.VMRunning})
		}
		h := &models.Host{ID: id, CPUCount: cpus, CPUUsage: cpu, MemUsage: cpu / 2, VMCount: len(vms)}
		store.mu.Lock()
		store.hosts[id], store.vms[id] = h, vms
		store.mu.Unlock()
		for age := from; age >= to; age -= 15 * time.Second {
			sample := *h
			sample.LastSeen = now.Add(-age)
			store.AppendHostMetric(id, &sample, nil)
		}
	}
	add("old", 2, 10, 3, 50*time.Minute, 0)
	add("off", 2, 90, 7, 50*time.Minute, 30*time.Minute)
	add("new", 6, 50, 1, time.Minute, 0)

	got := aggregateSeriesFromHosts(store)
	if len(got.T) != 101 || got.T[0] != now.Add(-50*time.Minute).Unix() || got.T[100] != now.Unix() {
		t.Fatalf("%d points", len(got.T))
	}
	for _, c := range []struct {
		age  time.Duration
		cpu  float64
		vms  int
		what string
	}{
		{40 * time.Minute, 50, 10, "two hosts"},
		{29 * time.Minute, 50, 10, "a report was missed"},
		{20 * time.Minute, 10, 3, "one is offline"},
		{0, 40, 4, "the new one counts by its CPUs"},
	} {
		i := 100 - int(c.age/aggregateStep)
		if got.CPUPct[i] != c.cpu || got.MemPct[i] != c.cpu/2 || got.VMs[i] != c.vms {
			t.Errorf("%s: CPU %v, memory %v, %d VMs, want %v and %d", c.what, got.CPUPct[i], got.MemPct[i], got.VMs[i], c.cpu, c.vms)
		}
	}
}

// The last report of a guest outlives its VM.
func TestGuestToolsThatNoLongerReportDoNotCount(t *testing.T) {
	s := NewStoreWithBackend(nil, t.TempDir()+"/state.json")
	guest := func(uuid, version string, age time.Duration) {
		s.guestData[uuid] = &guestEntry{Payload: models.GuestTelemetryPayload{VMUUID: uuid, KVMToolsVersion: version}, UpdatedAt: time.Now().Add(-age)}
	}
	guest("running", Version, time.Minute)
	guest("deleted", "0.0.1", 24*time.Hour)
	if h := checkGuestTools(s); h.Status != healthStatusGreen || h.Detail["total"] != "1" || h.Detail["outdated"] != "0" {
		t.Errorf("with a deleted VM: %+v", h)
	}
	guest("old", "0.0.1", time.Minute)
	if h := checkGuestTools(s); h.Status != healthStatusAmber || h.Detail["total"] != "2" || h.Detail["outdated"] != "1" {
		t.Errorf("with an old guest: %+v", h)
	}
}

func TestAgentRevisionFollowsLastReport(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	rev := strings.Repeat("a1", 20)
	for _, tc := range []struct{ stamp, want string }{
		{rev, rev}, {"", ""}, {rev, rev}, {rev + "-dirty", ""}, {"dev", ""}, {strings.Repeat("g", 40), ""},
	} {
		raw := map[string]string{"host_id": "test", "agent_version": Version}
		if tc.stamp != "" {
			raw["agent_revision"] = tc.stamp
		}
		body, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		var p models.TelemetryPayload
		if err := json.Unmarshal(body, &p); err != nil {
			t.Fatal(err)
		}
		p.Timestamp = time.Now()
		if err := s.ApplyTelemetry(&p); err != nil {
			t.Fatal(err)
		}
		health := computeHostBreakdown(s)
		if len(health) != 1 || health[0].Outdated {
			t.Fatalf("unexpected version status: %+v", health)
		}
		for _, row := range []any{s.GetHost("test"), health[0]} {
			b, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(b, &fields); err != nil {
				t.Fatal(err)
			}
			got, present := fields["agent_revision"]
			if fields["agent_version"] != Version || present != (tc.want != "") || (present && got != tc.want) {
				t.Errorf("%T after %q: version %v revision %v, want %s %q", row, tc.stamp, fields["agent_version"], got, Version, tc.want)
			}
		}
	}
}
