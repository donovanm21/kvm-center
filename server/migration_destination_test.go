package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"kvm-center/internal/models"
)

// A VM goes only to another host of the list.
func TestMigrationsGoToAKnownHost(t *testing.T) {
	for destination, want := range map[string]int{
		"192.0.2.20":             http.StatusOK,
		"":                       http.StatusConflict,
		"127.0.0.1":              http.StatusConflict, // the source itself
		"198.51.100.9":           http.StatusConflict,
		"target":                 http.StatusConflict,
		"no-address":             http.StatusConflict,
		"192.0.2.20/system?x=y#": http.StatusConflict,
	} {
		for _, action := range []string{"MIGRATE", "OFFLINE_MIGRATE"} {
			t.Run(action+" "+destination, func(t *testing.T) {
				s, u := migrationFixture(t)
				s.hosts["no-address"] = &models.Host{ID: "no-address", Status: models.HostOnline}
				calls := 0
				agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/command" {
						calls++
					}
					_, _ = w.Write([]byte(`{"success":true,"message":"done"}`))
				}))
				defer agent.Close()
				_, port, _ := net.SplitHostPort(agent.Listener.Addr().String())
				s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
				w := migrationRequest(s, u, models.APICommandRequest{RequestID: "r", Action: action, HostID: "source", VMUUID: "fixture-uuid", VMName: "fixture-vm",
					Params: map[string]string{"destination": destination}})
				if w.Code != want || (calls == 1) != (want == http.StatusOK) {
					t.Fatalf("%d %s, %d agent calls", w.Code, w.Body, calls)
				}
				if want != http.StatusOK && (len(s.GetMigrations()) != 0 || s.commandLog.List(1)[0].Outcome != "failed") {
					t.Errorf("migrations %v, task %s", s.GetMigrations(), s.commandLog.List(1)[0].Outcome)
				}
			})
		}
	}
}
