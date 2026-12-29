package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// saves fails the test unless everything can be saved and backed up, and
// people can sign in.
func saves(t *testing.T, s *Store) {
	t.Helper()
	d := s.persistDataLocked()
	if err := validateEntitySnapshot(&d); err != nil {
		t.Errorf("save: %v", err)
	}
	if _, err := reconcileOverlay(&d, &entityOverlay{Version: 8, Collections: map[string]map[string][]byte{}}); err != nil {
		t.Errorf("backup: %v", err)
	}
	if _, err := s.CreateSession("u1", "test"); err != nil {
		t.Errorf("sign-in: %v", err)
	}
}

func TestNotesOnlyForKnownVMs(t *testing.T) {
	s := newTestStore(t)
	const vm = "11111111-1111-4111-8111-111111111111"
	if err := s.ApplyTelemetry(&models.TelemetryPayload{HostID: "h1", VMs: []models.VM{{Name: "vm", UUID: vm}}}); err != nil {
		t.Fatal(err)
	}
	post := func(uuid, notes string) int {
		w := httptest.NewRecorder()
		handleVMNotes(s)(w, httptest.NewRequest(http.MethodPost, "/api/vms/notes", strings.NewReader(`{"uuid":"`+uuid+`","notes":"`+notes+`"}`)))
		return w.Code
	}
	for _, uuid := range []string{" " + vm, vm + `\t`, " ", "other"} {
		if code := post(uuid, "x"); code != http.StatusNotFound {
			t.Errorf("%q: %d", uuid, code)
		}
	}
	if code := post(vm, strings.Repeat("x", maxVMNote+1)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a very long note: %d", code)
	}
	if code := post(strings.ToUpper(vm), "kept"); code != http.StatusOK || s.GetVMByUUID(vm).Notes != "kept" {
		t.Errorf("a note of a known VM: %d", code)
	}
	if len(s.vmNotes) != 1 {
		t.Errorf("notes: %v", s.vmNotes)
	}
	saves(t, s)
}

func TestReportWithAmbiguousNames(t *testing.T) {
	s := newTestStore(t)
	if err := s.ApplyTelemetry(&models.TelemetryPayload{
		HostID:  "h1",
		VMs:     []models.VM{{Name: "a", UUID: "u"}, {Name: "b", UUID: "U"}, {Name: "c"}, {Name: "c"}},
		Storage: []models.StoragePool{{Name: "a|b"}, {Name: ""}, {Name: "good"}, {Name: "good"}},
	}); err != nil {
		t.Fatal(err)
	}
	if vms, pools := s.GetVMs("h1"), s.GetStorage("h1"); len(vms) != 2 || len(pools) != 1 || pools[0].Name != "good" {
		t.Errorf("%d VMs, %d pools", len(vms), len(pools))
	}
	saves(t, s)
}

func TestStartWithNamesOfEarlierVersions(t *testing.T) {
	file := t.TempDir() + "/data.json"
	if err := os.WriteFile(file, []byte(`{"users":{"u1":{"id":"u1","username":"alice","enabled":true}},"vm_notes":{" x":"bad","y":"good"},"storage":{"h1":[{"name":"a|b","host_id":"h1"},{"name":"c","host_id":"h1"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewStore(file)
	t.Cleanup(func() { s.saveWG.Wait() })
	if len(s.vmNotes) != 1 || s.vmNotes["y"] != "good" || len(s.storage["h1"]) != 1 {
		t.Errorf("notes %v, pools %d", s.vmNotes, len(s.storage["h1"]))
	}
	saves(t, s)
}

func TestSessionKeepsAShortUserAgent(t *testing.T) {
	s := newTestStore(t)
	sess, err := s.CreateSession("u1", strings.Repeat("é", 1<<19))
	if err != nil || len(sess.UserAgent) > 512 {
		t.Errorf("%d bytes, %v", len(sess.UserAgent), err)
	}
}

func requestAs(u *models.User, method, target, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	return r.WithContext(context.WithValue(r.Context(), userCtxKey, u))
}

func TestNamesInCommandsAndEnrolments(t *testing.T) {
	s := newTestStore(t)
	s.users["u1"].RoleIDs = []string{"role_admin"}
	for name, body := range map[string]string{
		"parameter":  `{"action":"START","host_id":"h1","params":{"a\u0000b":"x"}}`,
		"request ID": `{"action":"START","host_id":"h1","request_id":"` + strings.Repeat("x", 257) + `"}`,
	} {
		w := httptest.NewRecorder()
		handleCommand(s)(w, requestAs(s.users["u1"], http.MethodPost, "/api/command", body))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	enrol, _ := json.Marshal(map[string]any{"host_id": "new", "csr": genTestCSR(t, "new"), "system_info": map[string]string{"a\x00b": "x", "os": "Debian"}})
	handleEnrolmentRequest(s, newTestCA(t))(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/ca/enrollment-requests", strings.NewReader(string(enrol))))
	if p := s.listPendingEnrollments(); len(p) != 1 || len(p[0].SystemInfo) != 1 || p[0].SystemInfo["os"] != "Debian" {
		t.Errorf("%+v", p)
	}
}
