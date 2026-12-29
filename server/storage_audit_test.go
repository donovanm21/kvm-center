package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// Every attempt to change files on a hypervisor names the user, the host and
// the file, whether it worked, was refused by the agent or never got there.
func TestStorageFileChangesAreAudited(t *testing.T) {
	status, reply := http.StatusOK, `{"success":true,"path":"/pool/new.iso","size":4}`
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(reply))
	}))
	defer agent.Close()
	h := newIntegrationHarness(t)
	h.registerFirstAdmin("synthetic-admin", "synthetic-fixture-password")
	mux := http.NewServeMux()
	mux.Handle("/api/storage/upload", handleStorageUpload(h.Store))
	mux.Handle("/api/storage/file", handleStorageDelete(h.Store))
	user := h.Store.GetUserByUsername("synthetic-admin")
	u, _ := url.Parse(agent.URL)
	port, _ := strconv.Atoi(u.Port())
	h.Store.mu.Lock()
	h.Store.hosts["hv01"] = &models.Host{ID: "hv01", IP: u.Hostname(), AgentPort: port}
	h.Store.mu.Unlock()

	check := func(method, path, action, file string, success bool, errPart string) {
		t.Helper()
		before, _ := h.Store.GetAuditEvents(AuditFilter{Action: action})
		r := httptest.NewRequest(method, path, strings.NewReader("body"))
		mux.ServeHTTP(httptest.NewRecorder(), r.WithContext(context.WithValue(r.Context(), userCtxKey, user)))
		events, _ := h.Store.GetAuditEvents(AuditFilter{Action: action})
		if len(events) != len(before)+1 {
			t.Fatalf("%s %s: %d new events, want 1", method, path, len(events)-len(before))
		}
		// Events of the same millisecond are ordered by ID, so the new one is
		// not always first.
		e := events[slices.IndexFunc(events, func(e *models.AuditEvent) bool { return !slices.Contains(before, e) })]
		if e.ActorID != user.ID || e.Resource != "host/hv01" || e.Detail["path"] != file || e.Success != success || !strings.Contains(e.Error, errPart) {
			t.Fatalf("%s %s: event %+v", method, path, e)
		}
	}
	upload, remove := "/api/storage/upload?host=hv01&path=/pool", "/api/storage/file?host=hv01&path=/pool/old.iso"
	check("POST", upload, AuditStorageUpload, "/pool/new.iso", true, "")
	reply = `{"success":true,"path":"/pool/old.iso"}`
	check("DELETE", remove, AuditStorageDelete, "/pool/old.iso", true, "")
	status, reply = http.StatusForbidden, `{"error":"path outside allowed storage roots"}`
	check("POST", upload, AuditStorageUpload, "/pool", false, "outside allowed")
	check("DELETE", remove, AuditStorageDelete, "/pool/old.iso", false, "outside allowed")
	agent.Close()
	check("POST", upload, AuditStorageUpload, "/pool", false, "unreachable")
	check("DELETE", remove, AuditStorageDelete, "/pool/old.iso", false, "unreachable")
}
