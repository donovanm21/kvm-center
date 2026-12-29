package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"kvm-center/internal/models"
)

// An agent that reports over IPv6 is reached at that address.
func TestHostsWithAnIPv6Address(t *testing.T) {
	listener, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 here:", err)
	}
	var got []string
	agent := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path)
		_, _ = w.Write([]byte(`{"success":true,"message":"done"}`))
	})}}
	agent.Start()
	defer agent.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	s, u := migrationFixture(t)
	u.RoleIDs = []string{"role_admin"}
	s.hosts["source"].IP = "::1"
	s.hosts["source"].AgentPort, _ = strconv.Atoi(port)

	if w := migrationRequest(s, u, models.APICommandRequest{RequestID: "r", Action: "START", HostID: "source", VMUUID: "fixture-uuid", VMName: "fixture-vm"}); w.Code != http.StatusOK {
		t.Errorf("command: %d %s", w.Code, w.Body)
	}
	if err := sendAgentRetire(s, s.hosts["source"], false); err != nil {
		t.Error("retire:", err)
	}
	w := httptest.NewRecorder()
	handleConsoleToken(s)(w, httptest.NewRequest(http.MethodPost, "/api/vms/console-token?host=source&vm=fixture-vm", nil))
	var console struct{ URL string }
	_ = json.Unmarshal(w.Body.Bytes(), &console)
	if resp, err := http.Get(console.URL); err != nil {
		t.Errorf("console: %v %s", err, w.Body)
	} else {
		resp.Body.Close()
	}
	if len(got) != 3 || got[0] != "/command" || got[1] != "/command" || got[2] != "/console/fixture-vm" {
		t.Error(got)
	}
}
