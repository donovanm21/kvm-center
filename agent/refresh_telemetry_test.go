package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The server compares its records before and after the refresh. When the report
// was not accepted there is nothing to compare, and the agent has to say so.
func TestRefreshSaysThatTheReportWasRefused(t *testing.T) {
	status := http.StatusForbidden
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "host is retired", status)
	}))
	defer srv.Close()
	oldURL, oldClient := telemetryServerURL, telemetryClient
	defer func() { telemetryServerURL, telemetryClient = oldURL, oldClient }()
	telemetryServerURL, telemetryClient = srv.URL, nil

	refresh := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleRefreshTelemetry(w, httptest.NewRequest(http.MethodPost, "/refresh-telemetry", nil))
		return w
	}
	if w := refresh(); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "403: host is retired") {
		t.Errorf("refused report: %d %s", w.Code, w.Body)
	}
	status = http.StatusOK
	if w := refresh(); w.Code != http.StatusOK {
		t.Errorf("accepted report: %d %s", w.Code, w.Body)
	}
}

func TestGRPCAddressOfTheServer(t *testing.T) {
	t.Setenv("KVM_CENTER_GRPC_ADDR", "")
	for url, want := range map[string]string{
		"https://kvm.example.com:8190": "kvm.example.com:8190",
		"http://192.0.2.7:8090/":       "192.0.2.7:8190",
		"https://kvm.example.com":      "kvm.example.com:8190",
		"https://[2001:db8::7]:8190":   "[2001:db8::7]:8190",
		"https://[2001:db8::7]":        "[2001:db8::7]:8190",
	} {
		if got := deriveGRPCAddr(url); got != want {
			t.Errorf("%s: %s, want %s", url, got, want)
		}
	}
}
