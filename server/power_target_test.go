package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestPowerTargetByName(t *testing.T) {
	for _, action := range []string{"START", "POWER_CYCLE", "REVERT_SNAPSHOT"} {
		t.Run(action, func(t *testing.T) {
			s, u := migrationFixture(t)
			s.roles["migration-role"].Permissions = []string{models.PermVMLifecycle, models.PermVMSnapshot}
			const uuid = "22222222-2222-4222-8222-222222222222"
			s.vms["source"] = []*models.VM{{UUID: uuid, Name: "old", HostID: "source", State: models.VMStopped}}
			s.vms["target"] = []*models.VM{{UUID: uuid, Name: "old", HostID: "target", State: models.VMRunning}}
			sent := make(chan models.CommandRequest, 10)
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/command" {
					http.NotFound(w, r)
					return
				}
				var req models.CommandRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				sent <- req
				_, _ = w.Write([]byte(`{"success":true,"message":"done"}`))
			}))
			defer agent.Close()
			s.hosts["source"].AgentPort = agent.Listener.Addr().(*net.TCPAddr).Port
			var params map[string]string
			if action == "REVERT_SNAPSHOT" {
				params = map[string]string{"name": "checkpoint"}
			}
			command := func(id string, want int) *httptest.ResponseRecorder {
				t.Helper()
				req := models.APICommandRequest{HostID: "source", VMName: "renamed", Action: action, RequestID: id, Params: params}
				w := migrationRequest(s, u, req)
				if w.Code != want {
					t.Errorf("%s: HTTP %d, want %d: %s", id, w.Code, want, w.Body)
				}
				return w
			}
			// The native rename precedes its first inventory update.
			w := command("unknown", 409)
			if !strings.Contains(strings.ToLower(w.Body.String()), "refresh") || len(sent) != 0 {
				t.Fatal("unresolved name needs refresh guidance and no dispatch")
			}
			report := func(ids ...string) {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.vms["source"] = nil
				for _, id := range ids {
					s.vms["source"] = append(s.vms["source"], &models.VM{UUID: id, Name: "renamed", HostID: "source", State: models.VMStopped})
				}
			}
			const replacement = "33333333-3333-4333-8333-333333333333"
			report("")
			command("missing-uuid", 409)
			report(replacement, uuid)
			command("ambiguous", 409)
			report(uuid)
			command("duplicate", 409)
			report(replacement)
			if w := command("unknown", 409); w.Header().Get("X-Command-Replayed") != "true" {
				t.Fatal("lost cached refusal")
			}
			if len(sent) != 0 {
				t.Fatal("unexpected dispatch")
			}
			command("new", 200)
			select {
			case actual := <-sent:
				if actual.VMUUID != replacement || actual.VMName != "renamed" || actual.Action != action {
					t.Fatalf("wrong target: %+v", actual)
				}
			default:
				t.Fatal("no dispatch after refresh")
			}
			report("44444444-4444-4444-8444-444444444444")
			if w := command("new", 200); w.Header().Get("X-Command-Replayed") != "true" {
				t.Fatal("cached success lost after name reuse")
			}
			s.commandLog.Record(&models.CommandLogEntry{RequestID: "inflight", Action: action, HostID: "source", VMName: "renamed", Params: params, Outcome: "pending", SubmittedAt: time.Now()})
			command("inflight", 202)
			if len(sent) != 0 {
				t.Fatal("retry was redirected after name reuse")
			}
		})
	}
}
