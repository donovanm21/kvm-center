package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A refusal by the agent must reach the page as such, not as the end of the
// user's session, which is what the page takes a 401 for.
func TestAgentRefusalDoesNotEndTheSession(t *testing.T) {
	h := newIntegrationHarness(t)
	h.registerFirstAdmin("admin", "synthetic-password")
	reached := map[string]bool{}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached[r.URL.Path] = true
		http.Error(w, "command authentication failed", http.StatusUnauthorized)
	}))
	defer agent.Close()
	ip, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
	agentPort, _ := strconv.Atoi(port)
	h.Store.mu.Lock()
	h.Store.hosts["hv1"] = &models.Host{ID: "hv1", IP: ip, AgentPort: agentPort, LastSeen: time.Now()}
	h.Store.vms["hv1"] = []*models.VM{{UUID: "11111111-1111-4111-8111-111111111111", Name: "web", HostID: "hv1", State: models.VMRunning}}
	h.Store.mu.Unlock()

	user := h.Store.GetUserByUsername("admin")
	mux := http.NewServeMux()
	mux.HandleFunc("/api/command", handleCommand(h.Store))
	mux.HandleFunc("/api/vm-create-info", handleVMCreateInfo(h.Store))
	mux.HandleFunc("/api/vm-create", handleVMCreate(h.Store))
	mux.HandleFunc("/api/vms/screenshot", handleVMScreenshot(h.Store))
	mux.HandleFunc("/api/migrate-status", handleMigrateStatus(h.Store))
	mux.HandleFunc("/api/storage/file", handleStorageDelete(h.Store))
	mux.Handle("/api/hosts/", hostDetailRoute(h.Store))
	for _, c := range []struct {
		method, path string
		body         any
		agentPath    string
	}{
		{"POST", "/api/command", map[string]any{"action": "STOP", "host_id": "hv1", "vm_name": "web", "vm_uuid": "11111111-1111-4111-8111-111111111111"}, "/command"},
		{"GET", "/api/vm-create-info?host=hv1", nil, "/vm-create-info"},
		{"POST", "/api/vm-create?host=hv1", map[string]any{"host_id": "hv1", "name": "new", "memory_mb": 1024, "vcpus": 1, "disk_size_gb": 5}, "/vm-create"},
		{"GET", "/api/vms/screenshot?host=hv1&vm=web", nil, "/screenshot/web"},
		{"GET", "/api/migrate-status?host=hv1", nil, "/migrate-status"},
		{"POST", "/api/hosts/hv1/storage/pools/default/start", nil, "/pool/default/start"},
		{"POST", "/api/hosts/hv1/update-agent", nil, "/self-update"},
		{"DELETE", "/api/storage/file?host=hv1&path=/images/a.iso", nil, "/storage-file"},
	} {
		b, _ := json.Marshal(c.body)
		r := httptest.NewRequest(c.method, c.path, bytes.NewReader(b))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userCtxKey, user)))
		code, body := w.Code, w.Body
		if !reached[c.agentPath] {
			t.Errorf("%s: %d %s, the agent was not asked", c.path, code, body)
			continue
		}
		if code != http.StatusBadGateway || !strings.Contains(body.String(), "refused the signature of this server") {
			t.Errorf("%s: %d %s", c.path, code, body)
		}
	}
	// The command was refused, so nothing is left pending that blocks the VM.
	for _, e := range h.Store.commandLog.List(0) {
		if e.Outcome != "failed" {
			t.Errorf("command is %s", e.Outcome)
		}
	}
}
