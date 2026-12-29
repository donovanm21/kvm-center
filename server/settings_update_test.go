package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"kvm-center/internal/models"
)

// A script that sets one switch must not turn off what protects the fleet.
func TestSettingsUpdateChangesOnlyWhatItNames(t *testing.T) {
	s := newTestStore(t)
	want := s.GetFeatures()
	want.GRPCRequireClientCert, want.SSHStrictHostKeyChecking, want.DisableConsole = true, true, true
	want.SSHKnownHosts, want.PhantomHostPruneAfterDays, want.PublicURL = "hv1 ssh-ed25519 AAAA", 90, "https://kvm.example.org"
	s.SetFeatures(want)
	update := func(body string) int {
		w := httptest.NewRecorder()
		handleFeaturesUpdate(s).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/settings/update", strings.NewReader(body)))
		return w.Code
	}
	want.DisableMigrations, want.DisableConsole = true, false
	if code := update(`{"disable_migrations":true,"disable_console":false}`); code != http.StatusOK || s.GetFeatures() != want {
		t.Errorf("status %d, settings %+v, want %+v", code, s.GetFeatures(), want)
	}
	if code := update(`{"disable_snapshots":true,"disable_console":"yes"}`); code != http.StatusBadRequest || s.GetFeatures() != want {
		t.Errorf("after a wrong request: status %d, settings %+v", code, s.GetFeatures())
	}
}

func TestSettingsChangedAtOnceAreAllKept(t *testing.T) {
	s := newTestStore(t)
	var wg sync.WaitGroup
	for _, body := range []string{`{"disable_vm_create":true}`, `{"disable_vm_delete":true}`, `{"disable_snapshots":true}`, `{"disable_console":true}`, `{"disable_migrations":true}`} {
		wg.Go(func() {
			handleFeaturesUpdate(s).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		})
	}
	wg.Go(func() {
		handleSSHKnownHostsPut(s)(httptest.NewRecorder(), httptest.NewRequest(http.MethodPut, "/", strings.NewReader("hv1 key")))
	})
	wg.Wait()
	if f := s.GetFeatures(); !f.DisableVMCreate || !f.DisableVMDelete || !f.DisableSnapshots || !f.DisableConsole || !f.DisableMigrations || f.SSHKnownHosts != "hv1 key" {
		t.Errorf("a change was lost: %+v", f)
	}
}

func TestAuditShippingSecrets(t *testing.T) {
	s := newTestStore(t)
	const collector = "https://logs.example.org/in"
	for _, step := range []struct {
		what, body   string
		status       int
		token, basic string
	}{
		{"a token", `{"enabled":true,"type":"http","endpoint":"` + collector + `","bearer_token":"tok"}`, 200, "tok", ""},
		{"saved as shown", `{"enabled":true,"type":"http","endpoint":"` + collector + `/v2","bearer_token":"(configured)","basic_auth":""}`, 200, "tok", ""},
		{"left out", `{"enabled":false,"type":"http","endpoint":"` + collector + `"}`, 200, "tok", ""},
		{"another server", `{"enabled":true,"type":"http","endpoint":"https://other.example.org/in","bearer_token":"(configured)"}`, 400, "tok", ""},
		{"another protocol", `{"enabled":true,"type":"http","endpoint":"http://logs.example.org/in"}`, 400, "tok", ""},
		{"basic auth instead", `{"enabled":true,"type":"http","endpoint":"` + collector + `","bearer_token":"","basic_auth":"u:p"}`, 200, "", "u:p"},
		{"another server, entered again", `{"enabled":true,"type":"http","endpoint":"https://other.example.org/in","basic_auth":"v:q"}`, 200, "", "v:q"},
		{"removed for another server", `{"enabled":true,"type":"syslog","endpoint":"udp://log.example.org:514","basic_auth":""}`, 200, "", ""},
	} {
		w := httptest.NewRecorder()
		handleAuditShippingPut(s)(w, httptest.NewRequest(http.MethodPut, "/", strings.NewReader(step.body)))
		got := s.auditShippingSnapshot()
		if got == nil {
			got = &models.AuditShipping{}
		}
		if w.Code != step.status || got.BearerToken != step.token || got.BasicAuth != step.basic {
			t.Errorf("%s: status %d, token %q, basic auth %q", step.what, w.Code, got.BearerToken, got.BasicAuth)
		}
	}
}
