package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// A policy must not take a failed snapshot list for "nothing to delete".
func TestSnapshotPolicyReportsAFailedList(t *testing.T) {
	const vmName = "web?1 a"
	fail := true
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/snapshots/"+vmName:
			http.Error(w, "asked for "+r.URL.String(), http.StatusNotFound)
		case fail:
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"cannot list snapshots: synthetic"}`))
		default:
			_, _ = w.Write([]byte(`{"snapshots":[{"name":"before update"}]}`))
		}
	}))
	defer agent.Close()
	ip, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
	s := newTestStore(t)
	host := &models.Host{ID: "hv", IP: ip}
	host.AgentPort, _ = strconv.Atoi(port)
	s.hosts["hv"] = host
	vm := &models.VM{UUID: "u", Name: vmName, HostID: "hv"}

	policy := &models.SnapshotPolicy{ID: "p", RetentionKeep: 1}
	if err := s.pruneSnapshots(t.Context(), policy, host, vm); err == nil || !strings.Contains(err.Error(), "synthetic") {
		t.Errorf("failed list: %v", err)
	}
	fail = false
	snaps, err := s.agentListSnapshots(t.Context(), host, vm)
	if err != nil || len(snaps) != 1 || snaps[0].Name != "before update" {
		t.Errorf("list %+v, %v", snaps, err)
	}
}
