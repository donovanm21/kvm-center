package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// libvirt allows these characters in a pool name. Unescaped, "data#2" reached
// the agent as "data", which is another pool.
func TestPoolActionsNameTheirPool(t *testing.T) {
	var got string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Path
		w.Write([]byte(`{"success":true}`))
	}))
	defer agent.Close()
	u, _ := url.Parse(agent.URL)
	port, _ := strconv.Atoi(u.Port())
	s := NewStore(t.TempDir() + "/data.json")
	s.hosts["h1"] = &models.Host{ID: "h1", IP: u.Hostname(), AgentPort: port, LastSeen: time.Now()}
	for _, name := range []string{"data#2", "data?x", "my data", "50%"} {
		for _, tc := range [][3]string{
			{http.MethodDelete, "", ""}, {http.MethodPost, "/stop", "/stop"},
		} {
			got = ""
			w := httptest.NewRecorder()
			handleStoragePools(s)(w, httptest.NewRequest(tc[0], "/api/hosts/h1/storage/pools/"+url.PathEscape(name)+tc[1], nil))
			if want := tc[0] + " /pool/" + name + tc[2]; got != want {
				t.Errorf("the agent got %q, want %q (%d %s)", got, want, w.Code, w.Body)
			}
		}
	}
	s.saveWG.Wait()
}

func TestRefusedCertificateIsAuditedAsRefused(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir + "/data.json")
	cert, key := filepath.Join(dir, "a.crt"), filepath.Join(dir, "a.key")
	upload := auditTLSHandler(s, AuditTLSUpload, handleTLSUpload(cert, key))
	send := func(body string) {
		r := httptest.NewRequest(http.MethodPost, "/api/tls/upload", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		upload(httptest.NewRecorder(), r)
	}
	send(`{"cert":"x","key":"y"}`)
	auditTLSHandler(s, AuditTLSRegenerate, handleTLSRegenerate(cert, key))(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
	// By action: two events of the same millisecond are in the order of their IDs.
	refused, _ := s.GetAuditEvents(AuditFilter{Action: AuditTLSUpload})
	renewed, _ := s.GetAuditEvents(AuditFilter{Action: AuditTLSRegenerate})
	if len(refused) != 1 || len(renewed) != 1 {
		t.Fatalf("%d and %d events, want 1 and 1", len(refused), len(renewed))
	}
	if ev := refused[0]; ev.Success || !strings.Contains(ev.Error, "invalid cert/key pair") {
		t.Errorf("the refused upload is recorded as %v, %q", ev.Success, ev.Error)
	}
	if ev := renewed[0]; !ev.Success || ev.Error != "" {
		t.Errorf("the new certificate is recorded as %v, %q", ev.Success, ev.Error)
	}
	s.saveWG.Wait()
	if _, err := os.Stat(cert); err != nil {
		t.Error(err)
	}
}

func TestAuditListTakesANegativeOffset(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	s.AddAuditEvent(&models.AuditEvent{Action: "x"})
	s.saveWG.Wait()
	w := httptest.NewRecorder()
	handleAuditList(s)(w, httptest.NewRequest(http.MethodGet, "/api/audit?offset=-1", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
