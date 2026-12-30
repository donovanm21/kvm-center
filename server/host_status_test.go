package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A report proves that the host is alive now, whatever its clock says.
func TestHostStatusDoesNotDependOnTheClockOfTheHost(t *testing.T) {
	for _, at := range []string{"1970-01-01T00:00:10Z", time.Now().Add(-time.Hour).Format(time.RFC3339), time.Now().Add(48 * time.Hour).Format(time.RFC3339)} {
		s := newTestStore(t)
		s.hosts["h1"] = &models.Host{ID: "h1", IP: "192.0.2.1", AgentPort: 8081}
		before := time.Now()
		w := httptest.NewRecorder()
		handleTelemetry(s)(w, httptest.NewRequest(http.MethodPost, "/api/telemetry", strings.NewReader(`{"host_id":"h1","timestamp":"`+at+`"}`)))
		if w.Code >= 300 {
			t.Fatalf("%s: status %d: %s", at, w.Code, w.Body)
		}
		s.PrunePhantomHosts()
		h := s.GetHost("h1")
		if h == nil || h.Status != models.HostOnline {
			t.Fatalf("%s: host %+v, want it online", at, h)
		}
		if h.LastSeen.Before(before) || h.LastSeen.After(time.Now()) {
			t.Errorf("%s: last seen %s, want the time the report arrived", at, h.LastSeen)
		}
	}
}

// restarted returns a store that has loaded what a server saved before it was
// stopped for ten minutes.
func restarted(t *testing.T, h *models.Host, vms ...*models.VM) *Store {
	t.Helper()
	old := newTestStore(t)
	h.LastSeen = time.Now().Add(-10 * time.Minute)
	old.mu.Lock()
	old.hosts[h.ID] = h
	old.vms[h.ID] = vms
	old.mu.Unlock()
	if err := old.SaveChecked(); err != nil {
		t.Fatal(err)
	}
	s := NewStore(old.dataFile)
	t.Cleanup(func() { s.saveWG.Wait() })
	s.notifyQueue = make(chan *models.NotificationEvent, 10)
	return s
}

func nextNotification(t *testing.T, s *Store) string {
	t.Helper()
	select {
	case ev := <-s.notifyQueue:
		return ev.Type
	case <-time.After(5 * time.Second):
		return "none"
	}
}

func TestHostThatFailedWhileTheServerWasDownIsReported(t *testing.T) {
	s := restarted(t, &models.Host{ID: "h1", Status: models.HostOnline})
	s.MarkOfflineHosts()
	if n := len(s.notifyQueue); n != 0 {
		t.Fatalf("%d notifications before the host had time to report", n)
	}
	if got := s.GetHost("h1").Status; got != models.HostOffline {
		t.Errorf("shown as %s, want offline", got)
	}
	// Another restart in these two minutes must not lose the outage.
	if err := s.SaveChecked(); err != nil {
		t.Fatal(err)
	}
	queue := s.notifyQueue
	s = NewStore(s.dataFile)
	t.Cleanup(func() { s.saveWG.Wait() })
	s.notifyQueue = queue
	s.startedAt = time.Now().Add(-3 * time.Minute)
	s.MarkOfflineHosts()
	if got := nextNotification(t, s); got != NotifyHostOffline {
		t.Fatalf("notification %s, want %s", got, NotifyHostOffline)
	}
	s.MarkOfflineHosts()
	if n := len(s.notifyQueue); n != 0 {
		t.Fatal("the same outage was reported twice")
	}
}

func TestHostThatReturnsAfterARestartOfTheServerHasRecovered(t *testing.T) {
	s := restarted(t, &models.Host{ID: "h1", Status: models.HostOffline, ExpectedDown: true})
	if err := s.ApplyTelemetry(&models.TelemetryPayload{HostID: "h1", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := nextNotification(t, s); got != NotifyHostRecovered {
		t.Fatalf("notification %s, want %s", got, NotifyHostRecovered)
	}
	if s.GetHost("h1").ExpectedDown {
		t.Error("the host is still expected to be down, which would hide its next outage")
	}
}

func TestVMThatCrashedWhileTheServerWasDownIsReported(t *testing.T) {
	const id = "AAAAAAAA-1111-4111-8111-111111111111"
	s := restarted(t, &models.Host{ID: "h1", Status: models.HostOnline}, &models.VM{UUID: id, Name: "web", HostID: "h1", State: models.VMRunning})
	if err := s.ApplyTelemetry(&models.TelemetryPayload{HostID: "h1", Timestamp: time.Now(), VMs: []models.VM{{UUID: id, Name: "web", State: models.VMCrashed}}}); err != nil {
		t.Fatal(err)
	}
	if got := nextNotification(t, s); got != NotifyVMCrashed {
		t.Fatalf("notification %s, want %s", got, NotifyVMCrashed)
	}
}

func TestHostThatRebootsFastIsNotExpectedDownAnyMore(t *testing.T) {
	for _, c := range []struct {
		before, after string
		still         bool
	}{
		{"41d 3h 9m", "0h 0m", false},
		{"0h 9m", "0h 1m", false},
		{"1d 0h 0m", "23h 59m", false},
		{"23h 59m", "1d 0h 0m", true}, // it has not gone down yet
		{"0h 9m", "0h 9m", true},
		{"0h 9m", "", true}, // unknown
	} {
		s := restarted(t, &models.Host{ID: "h1", Status: models.HostOnline, Uptime: c.before, LastSeen: time.Now()})
		if err := s.SetHostExpectedDown("h1", "new kernel", "", time.Time{}); err != nil {
			t.Fatal(err)
		}
		if err := s.ApplyTelemetry(&models.TelemetryPayload{HostID: "h1", Timestamp: time.Now(), Uptime: c.after}); err != nil {
			t.Fatal(err)
		}
		if err := s.work.seal(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := s.GetHost("h1").ExpectedDown; got != c.still {
			t.Errorf("uptime %q then %q: expected down is %v, want %v", c.before, c.after, got, c.still)
		}
	}
}
