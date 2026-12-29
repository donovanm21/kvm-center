package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The agent answers when an action is done. It allows a minute for a guest to
// shut down and five for a snapshot; giving up before is no sign of a fault.
func TestCommandTimeoutIsLongerThanTheAction(t *testing.T) {
	for action, takes := range map[string]time.Duration{
		"START":           time.Minute,
		"power_cycle":     90 * time.Second,
		"SNAPSHOT":        5 * time.Minute,
		"REVERT_SNAPSHOT": 5 * time.Minute,
		"DELETE_VM":       time.Minute,
		"CHANGE_MEDIA":    30 * time.Second,
		"EDIT_VM":         30 * time.Second,
	} {
		if got := commandTimeout(action, nil); got <= takes {
			t.Errorf("%s: the server waits %s, the agent allows %s", action, got, takes)
		}
	}
	if got := commandTimeout("EDIT_VM", map[string]string{"allow_shutdown": "true"}); got <= 5*time.Minute {
		t.Errorf("EDIT_VM with shutdown: the server waits %s", got)
	}
}

// A lost answer does not mean that the agent cannot be reached, or that
// nothing has happened.
func TestLostAnswerIsNotCalledUnreachable(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent http.HandlerFunc
		want  string
		// outcome of the command. One that was never sent has failed; while it
		// is pending, every other action for the VM is refused.
		outcome string
	}{
		{"connection lost", func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }, "may still be running", "pending"},
		{"agent down", nil, "agent unreachable", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, u := migrationFixture(t)
			s.roles["migration-role"].Permissions = []string{"vm.lifecycle", "vm.create"}
			agent := httptest.NewServer(tc.agent)
			defer agent.Close()
			_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
			s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
			if tc.agent == nil {
				agent.Close()
			}
			vm := s.vms["source"][0]
			r := httptest.NewRequest(http.MethodPost, "/api/command", strings.NewReader(`{"request_id":"r1","action":"POWER_CYCLE","host_id":"source","vm_uuid":"`+vm.UUID+`","vm_name":"`+vm.Name+`"}`))
			w := httptest.NewRecorder()
			handleCommand(s)(w, r.WithContext(context.WithValue(r.Context(), userCtxKey, u)))
			if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("status %d, %s, want %q", w.Code, w.Body, tc.want)
			}
			if got := s.commandLog.List(0)[0].Outcome; got != tc.outcome {
				t.Errorf("the command is %s, want %s", got, tc.outcome)
			}
			r = httptest.NewRequest(http.MethodPost, "/api/vm-create?host=source", strings.NewReader(`{"name":"new"}`))
			handleVMCreate(s)(httptest.NewRecorder(), r.WithContext(context.WithValue(r.Context(), userCtxKey, u)))
			events, _ := s.GetAuditEvents(AuditFilter{Action: AuditVMCreate})
			if len(events) != 1 || events[0].Resource != "vm/new" || events[0].Success || events[0].Error == "" {
				t.Errorf("audit of a VM creation without an answer: %+v", events)
			}
		})
	}
}
