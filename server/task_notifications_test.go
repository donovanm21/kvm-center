package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// What the server reports has to reach a channel that chose it in the list of
// the settings, and no other channel.
func TestTaskAndEnrolmentNotificationsReachTheirChannel(t *testing.T) {
	s := newTestStore(t)
	got := make(chan models.NotificationEvent, 8)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev models.NotificationEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			t.Error(err)
		}
		ev.Message = strings.TrimPrefix(r.URL.Path, "/")
		got <- ev
	}))
	defer hook.Close()
	chosen := map[string]bool{}
	for _, name := range AllNotifyTypes { // what the settings offer
		chosen[name] = strings.HasPrefix(name, "command.") || strings.HasPrefix(name, "ca.enrolment.")
	}
	s.SetNotifications(&models.NotificationConfig{Channels: []*models.NotificationChannel{
		{ID: "a", Name: "a", Kind: "webhook", Enabled: true, WebhookURL: hook.URL + "/chosen", EventTypes: chosen},
		{ID: "b", Name: "b", Kind: "webhook", Enabled: true, WebhookURL: hook.URL + "/other", EventTypes: map[string]bool{NotifyVMCrashed: true}},
	}})
	s.notifyQueue = make(chan *models.NotificationEvent, 8)

	notifyTaskOutcome(s, &models.CommandLogEntry{RequestID: "r1", Action: "START", HostID: "hv1", VMName: "web", VMUUID: "u-1"}, "failed", "no memory")
	notifyTaskOutcome(s, &models.CommandLogEntry{RequestID: "r2", Action: "STORAGE", HostID: "hv1"}, "cancelled", "")
	notifyTaskOutcome(s, &models.CommandLogEntry{RequestID: "r3", Action: "STOP", HostID: "hv1", VMName: "web", VMUUID: "u-1"}, "unknown", "")
	submitted := httptest.NewRecorder()
	body, _ := json.Marshal(map[string]string{"host_id": "hv2.lan", "csr": genTestCSR(t, "hv2.lan")})
	handleEnrolmentRequest(s, newTestCA(t))(submitted, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
	if submitted.Code != http.StatusCreated {
		t.Fatal(submitted.Code, submitted.Body)
	}
	for len(s.notifyQueue) > 0 {
		s.dispatchNotification(<-s.notifyQueue)
	}
	for _, want := range []struct{ kind, resource, severity string }{
		{"command.failed", "vm/u-1", "critical"},
		{"command.cancelled", "host/hv1", "warning"},
		{"command.unknown", "vm/u-1", "warning"},
		{"ca.enrolment.request", "hypervisor/hv2.lan", "warning"},
	} {
		select {
		case ev := <-got:
			if ev.Type != want.kind || ev.Resource != want.resource || ev.Severity != want.severity || ev.Message != "chosen" {
				t.Errorf("got %+v, want %+v", ev, want)
			}
		default:
			t.Errorf("%s did not arrive", want.kind)
		}
	}
	if len(got) > 0 {
		t.Errorf("unexpected: %+v", <-got)
	}
}

func TestNotifyTaskOutcome_SuccessNoOpUntilOptIn(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	t.Cleanup(func() { s.saveWG.Wait() })
	u := &models.User{ID: "u1", Username: "alice", Enabled: true}
	if err := s.CreateUser(u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	captured := make(chan *models.NotificationEvent, 1)
	prev := s.notifyQueue
	s.notifyQueue = captured
	t.Cleanup(func() { s.notifyQueue = prev })

	notifyTaskOutcome(s, &models.CommandLogEntry{ActorID: "u1", Action: "MIGRATE"}, "success", "ok")
	select {
	case ev := <-captured:
		t.Fatalf("success without opt-in should be silent, got %+v", ev)
	default:
	}

	// Opt-in for MIGRATE; should fire.
	if err := s.UpdateUser("u1", func(u *models.User) error {
		u.NotifyTaskSuccessActions = []string{"MIGRATE"}
		return nil
	}); err != nil {
		t.Fatalf("UpdateUser: %v", err)
	}
	notifyTaskOutcome(s, &models.CommandLogEntry{ActorID: "u1", Action: "MIGRATE"}, "success", "ok")
	select {
	case ev := <-captured:
		if ev.Type != "command.success" {
			t.Fatalf("type = %s", ev.Type)
		}
	default:
		t.Fatal("opt-in success should fire")
	}
}
