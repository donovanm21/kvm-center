package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// Reading the settings masks the signing secret in the answer. It must not
// mask the stored one, which signs every webhook.
func TestNotificationSettingsReadKeepsWebhookSecret(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	t.Cleanup(func() { s.saveWG.Wait() })
	s.SetNotifications(&models.NotificationConfig{Channels: []*models.NotificationChannel{
		{ID: "c1", Kind: "webhook", Enabled: true, WebhookSecret: "fixture-secret", EventTypes: map[string]bool{"host.offline": true}},
	}})
	stored := func() string {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return s.notifications.Channels[0].WebhookSecret
	}

	w := httptest.NewRecorder()
	handleNotifications(s)(w, httptest.NewRequest(http.MethodGet, "/api/settings/notifications", nil))
	if body := w.Body.String(); strings.Contains(body, "fixture-secret") || !strings.Contains(body, `"webhook_secret":"********"`) {
		t.Fatalf("answer does not mask the secret: %s", body)
	}
	if got := stored(); got != "fixture-secret" {
		t.Fatalf("stored secret is %q after a read", got)
	}

	// The page sends the mask back when the admin saves something else.
	w = httptest.NewRecorder()
	handleNotifications(s)(w, httptest.NewRequest(http.MethodPut, "/api/settings/notifications",
		strings.NewReader(`{"channels":[{"id":"c1","kind":"webhook","enabled":true,"webhook_secret":"********"}]}`)))
	if got := stored(); w.Code != http.StatusOK || got != "fixture-secret" {
		t.Fatalf("status %d, stored secret is %q after an unrelated save", w.Code, got)
	}
}
