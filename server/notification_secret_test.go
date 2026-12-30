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

// Nobody can read a stored password or token. It must not go to another
// server because somebody changed only the address.
func TestStoredSecretIsNotSentToANewAddress(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	t.Cleanup(func() { s.saveWG.Wait() })
	put := func(h http.HandlerFunc, body string) int {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body)))
		return w.Code
	}
	const mask = "********"
	for _, c := range []struct {
		name, body, secret string
		code               int
		want               string
	}{
		{"other host", `"smtp_host":"other.fixture","smtp_port":587`, mask, 400, "stored"},
		{"other port", `"smtp_host":"mail.fixture","smtp_port":2525`, mask, 400, "stored"},
		{"no host", `"smtp_port":587`, mask, 400, "stored"},
		{"same server", `"smtp_host":"Mail.fixture","smtp_user":"u"`, mask, 200, "stored"},
		{"entered again", `"smtp_host":"other.fixture"`, "new", 200, "new"},
		{"cleared", `"smtp_host":"other.fixture"`, "", 200, ""},
	} {
		s.SetNotifications(&models.NotificationConfig{SMTPHost: "mail.fixture", SMTPPort: 587, SMTPPassword: "stored"})
		code := put(handleNotifications(s), `{"channels":[],`+c.body+`,"smtp_password":"`+c.secret+`"}`)
		if got := s.GetNotifications().SMTPPassword; code != c.code || got != c.want {
			t.Errorf("SMTP, %s: status %d, password %q", c.name, code, got)
		}
	}
	for _, c := range []struct {
		name, url, secret string
		code              int
		want              string
	}{
		{"other server", "https://other.fixture:8086", mask, 400, "stored"},
		{"without TLS", "http://influx.fixture:8086", mask, 400, "stored"},
		{"no address", "", mask, 400, "stored"},
		{"same server", "https://influx.fixture:8086/", mask, 200, "stored"},
		{"entered again", "https://other.fixture:8086", "new", 200, "new"},
		{"cleared", "https://other.fixture:8086", "", 200, ""},
	} {
		s.SetMetricsConfig(&models.MetricsConfig{URL: "https://influx.fixture:8086", Token: "stored"})
		code := put(handleMetricsSettings(s), `{"url":"`+c.url+`","token":"`+c.secret+`"}`)
		if got := s.metricsConfigSnapshot().Token; code != c.code || got != c.want {
			t.Errorf("InfluxDB, %s: status %d, token %q", c.name, code, got)
		}
	}

	// Without a stored secret there is nothing to enter again.
	s.SetNotifications(&models.NotificationConfig{SMTPHost: "mail.fixture"})
	s.SetMetricsConfig(&models.MetricsConfig{URL: "https://influx.fixture"})
	if a, b := put(handleNotifications(s), `{"channels":[],"smtp_host":"other.fixture"}`), put(handleMetricsSettings(s), `{"url":"https://other.fixture"}`); a != 200 || b != 200 {
		t.Errorf("without a stored secret: %d and %d", a, b)
	}
}
