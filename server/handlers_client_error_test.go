package main

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"testing"
)

// The web UI tells people that a page error "has been reported to the server
// log", so the report has to arrive there: on one line, shortened, and only
// from people who are signed in.
func TestPageErrorIsInTheServerLog(t *testing.T) {
	h := newIntegrationHarness(t)
	prior := log.Writer()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(prior)
	report := map[string]string{
		"message": "synthetic failure\n2026/01/01 forged line",
		"stack":   strings.Repeat("s", 100_000),
		"url":     "https://kvm.example/vms",
	}
	if code, _ := h.do("POST", "/api/client-error", report); code != http.StatusUnauthorized || strings.Contains(logs.String(), "synthetic failure") {
		t.Errorf("without a session: %d, log %q", code, logs.String())
	}
	h.registerFirstAdmin("synthetic-admin", "synthetic-password")
	logs.Reset()
	if code, body := h.do("POST", "/api/client-error", report); code != http.StatusNoContent {
		t.Fatalf("report: %d %s", code, body)
	}
	_, got, _ := strings.Cut(logs.String(), "web UI error: ")
	got, rest, _ := strings.Cut(got, "\n")
	if len(got) > 6000 || strings.Contains(rest, "forged") {
		t.Errorf("%d bytes, then %.300q", len(got), rest)
	}
	for _, want := range []string{`user="synthetic-admin"`, `url="https://kvm.example/vms"`, `synthetic failure\n2026`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %.300s", want, got)
		}
	}
}
