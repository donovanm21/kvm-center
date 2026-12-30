package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestReportedKeysAreOneLineEach(t *testing.T) {
	s := NewStoreWithBackend(nil, t.TempDir()+"/state.json")
	if err := s.ApplyTelemetry(&models.TelemetryPayload{
		HostID: "hv1", IP: "192.0.2.1", Timestamp: time.Now(),
		SSHHostKeys:    []string{"ssh-ed25519 ONE root@hv1\nhv2 ssh-ed25519 OTHER", " ssh-rsa TWO\r\n"},
		MigratorPubkey: "ssh-ed25519 MIGRATOR kvm-migrator@hv1\nssh-ed25519 OTHER",
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		handler http.HandlerFunc
		want    string
	}{
		{handleAgentMigratorAuthorizedKeys(s), "ssh-ed25519 MIGRATOR kvm-migrator@hv1\n"},
		{handleAgentSSHKnownHosts(s), "# fleet-auto (v5.56.1) — agent telemetry SSHHostKeys per host\n" +
			"hv1,192.0.2.1 ssh-ed25519 ONE root@hv1\nhv1,192.0.2.1 ssh-rsa TWO\n"},
	} {
		w := httptest.NewRecorder()
		tc.handler(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := w.Body.String(); got != tc.want {
			t.Errorf("got:\n%swant:\n%s", got, tc.want)
		}
	}
}
