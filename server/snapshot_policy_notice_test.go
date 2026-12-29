package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A policy that stops working for a VM is announced, once, and again after it
// has worked in between. A VM that is off is no failure.
func TestFailingSnapshotPolicyIsAnnouncedOnce(t *testing.T) {
	refuse, list := "", http.StatusOK
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/snapshots/"):
			w.WriteHeader(list)
			_, _ = w.Write([]byte(`{"snapshots":[]}`))
		case refuse != "":
			_, _ = w.Write([]byte(`{"success":false,"message":"` + refuse + `"}`))
		default:
			_, _ = w.Write([]byte(`{"success":true}`))
		}
	}))
	defer agent.Close()
	ip, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
	s := newTestStore(t)
	host := &models.Host{ID: "hv", IP: ip, Status: models.HostOnline, LastSeen: time.Now()}
	host.AgentPort, _ = strconv.Atoi(port)
	s.hosts["hv"] = host
	s.vms["hv"] = []*models.VM{
		{UUID: "u-1", Name: "web", HostID: "hv", State: models.VMRunning},
		{UUID: "u-2", Name: "off", HostID: "hv", State: models.VMStopped},
	}
	p := &models.SnapshotPolicy{ID: "p", Name: "nightly", Enabled: true, EveryMinutes: 1, RetentionKeep: 1, VMUUIDs: []string{"u-1", "u-2"}}
	s.snapshotPolicies["p"] = p
	s.notifyQueue = make(chan *models.NotificationEvent, 8)

	for _, step := range []struct {
		refuse string
		list   int
		want   string
	}{
		{"", 200, ""},
		{"no space left", 200, "no space left"},
		{"no space left", 200, ""},
		{"", 200, ""},
		{"", 502, "listing snapshots"},
		{"no space left", 502, ""},
	} {
		refuse, list = step.refuse, step.list
		s.runOneSnapshotPolicy(t.Context(), p, time.Now().UTC())
		got := ""
		if len(s.notifyQueue) > 0 {
			ev := <-s.notifyQueue
			got = ev.Message
			if ev.Type != NotifySnapPolicyFail || ev.Resource != "vm/u-1" || !strings.Contains(ev.Title, "nightly") {
				t.Errorf("%+v", ev)
			}
		}
		if (got == "") != (step.want == "") || !strings.Contains(got, step.want) || len(s.notifyQueue) > 0 {
			t.Errorf("%+v: announced %q, %d more", step, got, len(s.notifyQueue))
		}
	}
}
