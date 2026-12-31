package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestUnsubscribedBurstPreservesHostOffline(t *testing.T) {
	s := newTestStore(t)
	got := make(chan string, notifyQueueSize+5)
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev models.NotificationEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			t.Error(err)
			return
		}
		got <- ev.Resource
		if ev.Resource == "first" {
			<-resume
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	s.SetNotifications(&models.NotificationConfig{
		Channels: []*models.NotificationChannel{{
			ID: "ops", Kind: "webhook", Enabled: true, WebhookURL: hook.URL,
			EventTypes: map[string]bool{NotifyHostOffline: true},
		}},
	})
	// Restart with the saved subscription so the first event exercises startup.
	s.saveWG.Wait()
	s = NewStore(s.dataFile)
	defer s.saveWG.Wait()
	ctx, cancel := context.WithCancel(context.Background())
	s.startNotificationDispatcher(ctx)
	defer func() {
		release()
		cancel()
		wait, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := s.work.seal(wait); err != nil {
			t.Error(err)
		}
	}()
	send := func(kind, id string) { s.fireNotification(&models.NotificationEvent{Type: kind, Resource: id}) }
	expect := func(id string) {
		t.Helper()
		select {
		case value := <-got:
			if value != id {
				t.Fatalf("got %q, want %q", value, id)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing %q", id)
		}
	}
	send(NotifyHostOffline, "first")
	expect("first")
	// Keep the worker on its first delivery while the burst arrives.
	for range notifyQueueSize {
		send("alarm.fired", "unsubscribed")
	}
	send(NotifyHostOffline, "second")
	release()
	// A final selected event behind the burst distinguishes a dropped
	// notification from a slow consumer.
	select {
	case s.notifyQueue <- &models.NotificationEvent{Type: NotifyHostOffline, Resource: "barrier"}:
	case <-time.After(5 * time.Second):
		t.Fatal("worker stuck")
	}
	expect("second")
	expect("barrier")
}

func TestNotificationQueueTracksSubscriptions(t *testing.T) {
	s := newTestStore(t)
	s.notifyQueue = make(chan *models.NotificationEvent, 4)
	check := func(kind string, want bool) {
		t.Helper()
		s.fireNotification(&models.NotificationEvent{Type: kind})
		select {
		case ev := <-s.notifyQueue:
			if !want || ev.Type != kind {
				t.Fatalf("unexpected queued event %s", ev.Type)
			}
		default:
			if want {
				t.Fatalf("missing queued event %s", kind)
			}
		}
	}
	s.SetNotifications(&models.NotificationConfig{
		EventTypes: map[string]bool{NotifyHostOffline: true, NotifyVMCrashed: false},
		Channels: []*models.NotificationChannel{
			{Enabled: true, EventTypes: map[string]bool{}},
			{Enabled: true, EventTypes: map[string]bool{NotifyMigrationFailed: true, NotifyHostOffline: false}},
			{Enabled: false, EventTypes: map[string]bool{NotifyVMCrashed: true}},
		},
	})
	check(NotifyHostOffline, true)
	check(NotifyMigrationFailed, true)
	check(NotifyVMCrashed, false)
	cfg := s.GetNotifications()
	cfg.Channels[0].Enabled = false
	cfg.Channels[1].EventTypes = map[string]bool{NotifyMigrationFailed: false}
	s.SetNotifications(cfg)
	check(NotifyHostOffline, false)
	check(NotifyMigrationFailed, false)
	cfg = s.GetNotifications()
	cfg.Channels[1].EventTypes = nil
	s.SetNotifications(cfg)
	check(NotifyHostOffline, true)
	s.SetNotifications(nil)
	check(NotifyHostOffline, false)
}

func TestNotificationQueueConcurrentSettings(t *testing.T) {
	s := newTestStore(t)
	s.notifyQueue = make(chan *models.NotificationEvent, 128)
	configure := func(offline bool) {
		s.SetNotifications(&models.NotificationConfig{
			Channels:   []*models.NotificationChannel{{Enabled: true}},
			EventTypes: map[string]bool{NotifyHostOffline: offline, NotifyHostRecovered: true},
		})
	}
	configure(true)
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 64 {
			configure(i%2 == 0)
		}
	})
	for range 64 {
		s.fireNotification(&models.NotificationEvent{Type: NotifyHostRecovered})
		s.fireNotification(&models.NotificationEvent{Type: NotifyVMCrashed})
	}
	wg.Wait()
	if n := len(s.notifyQueue); n != 64 {
		t.Fatalf("queued %d events, want 64 recoveries", n)
	}
	for len(s.notifyQueue) > 0 {
		if ev := <-s.notifyQueue; ev.Type != NotifyHostRecovered {
			t.Fatalf("unexpected event %s", ev.Type)
		}
	}
}
