package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// An update restarts the agent, so it must not begin while the agent works.
func TestSelfUpdateRefusedWhileBusy(t *testing.T) {
	downloads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads++
		http.NotFound(w, r) // far enough: nothing may be installed here
	}))
	defer server.Close()
	oldPath, oldURL := selfUpdateBinaryPath, selfUpdateServerURL
	selfUpdateBinaryPath, selfUpdateServerURL = t.TempDir()+"/agent", server.URL
	defer func() { selfUpdateBinaryPath, selfUpdateServerURL = oldPath, oldURL }()

	update := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleSelfUpdate(w, httptest.NewRequest(http.MethodPost, "/self-update"+query, strings.NewReader("{}")))
		return w
	}
	refused := func(what string) {
		t.Helper()
		if w := update(""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), what) || downloads != 0 {
			t.Errorf("during %s: %d %s, %d downloads; want a refusal that names it", what, w.Code, w.Body, downloads)
		}
	}

	executeClaimedCommand(models.CommandRequest{RequestID: "r1", Action: "POWER_CYCLE", VMName: "web"},
		func(http.ResponseWriter, models.CommandRequest) { refused("POWER_CYCLE of web") })
	asWork("an upload", func(http.ResponseWriter, *http.Request) { refused("an upload") })(nil, nil)

	if w := update(""); downloads != 1 {
		t.Errorf("idle: %d %s, %d downloads; want the update to begin", w.Code, w.Body, downloads)
	}
	done := startWork("an upload")
	if update("?force=1"); downloads != 2 {
		t.Error("force did not begin the update")
	}

	waited := make(chan struct{})
	go func() { waitForWork(time.Millisecond); close(waited) }()
	select {
	case <-waited:
		t.Error("did not wait for the running work")
	case <-time.After(50 * time.Millisecond):
	}
	setLiveMigrateActive("m1", "web", "198.51.100.2", true)
	done()
	select {
	case <-waited:
		t.Error("did not wait for the running migration")
	case <-time.After(50 * time.Millisecond):
	}
	setLiveMigrateActive("m1", "web", "198.51.100.2", false)
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Error("still waits after the work ended")
	}
}

// A crashed command must not block updates for ever.
func TestRunningWorkEndsAfterPanic(t *testing.T) {
	executeClaimedCommand(models.CommandRequest{RequestID: "r2", Action: "START", VMName: "web"},
		func(http.ResponseWriter, models.CommandRequest) { panic("synthetic") })
	if work := runningWork(); work != "" {
		t.Errorf("a command that ended with a panic still counts as running: %s", work)
	}
}
