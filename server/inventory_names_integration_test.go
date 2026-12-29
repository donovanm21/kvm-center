//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// Nothing that is sent from outside may keep MongoDB from saving the rest.
func TestMongoIntegrationNamesFromOutside(t *testing.T) {
	b := newMongoIntegrationBackend(t)
	s := NewStoreWithBackend(b, filepath.Join(t.TempDir(), "unused.json"))
	t.Cleanup(func() { s.saveWG.Wait() })
	s.users["u1"] = &models.User{ID: "u1", Username: "alice", Enabled: true, RoleIDs: []string{"role_admin"}}
	s.hosts["h1"] = &models.Host{ID: "h1", IP: "127.0.0.1", AgentPort: 1}

	enrol, _ := json.Marshal(map[string]any{"host_id": "new", "csr": genTestCSR(t, "new"), "system_info": map[string]string{"a\x00b": "x", "os": "Debian"}})
	w := httptest.NewRecorder()
	handleEnrolmentRequest(s, newTestCA(t))(w, httptest.NewRequest(http.MethodPost, "/api/ca/enrollment-requests", strings.NewReader(string(enrol))))
	if w.Code != http.StatusCreated {
		t.Fatalf("enrolment: %d %s", w.Code, w.Body)
	}
	if err := s.SaveChecked(); err != nil {
		t.Errorf("after an enrolment request: %v", err)
	}
	command := []byte(`{"action":"START","host_id":"h1","vm_name":"vm","params":{"a\u0000b":"x"}}`)
	handleCommand(s)(httptest.NewRecorder(), requestAs(s.users["u1"], http.MethodPost, "/api/command", string(command)))
	if err := s.SaveChecked(); err != nil {
		t.Errorf("after a command: %v", err)
	}
}
