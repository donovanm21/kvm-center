package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestRemovedHostsAreListedNewestFirst(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	now := time.Now()
	s.removedHosts = map[string]*models.RemovedHost{}
	for i, id := range []string{"d", "a", "c", "b", "e"} {
		s.removedHosts[id] = &models.RemovedHost{HostID: id, RemovedAt: now.Add(time.Duration(i/2) * time.Hour)}
	}
	for range 20 { // a map has another order each time
		got := ""
		for _, h := range s.ListRemovedHosts() {
			got += h.HostID
		}
		if got != "ebcad" {
			t.Fatalf("order %q", got)
		}
	}
}

func TestNoWarningForTheCertificateOfARemovedHost(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	s.notifyQueue = make(chan *models.NotificationEvent, 10)
	now := time.Now()
	for _, id := range []string{"kept", "gone"} {
		s.hypervisorCerts[id] = &models.HypervisorCert{HostID: id, NotAfter: now.Add(24 * time.Hour)}
	}
	s.removedHosts = map[string]*models.RemovedHost{"gone": {HostID: "gone", RemovedAt: now}}
	runExpiryCheck(s, nil, nil, newCertWatcherState(), now)
	close(s.notifyQueue)
	var got []string
	for ev := range s.notifyQueue {
		got = append(got, ev.Resource)
	}
	if strings.Join(got, " ") != "hypervisor:kept" {
		t.Errorf("warned about %q", got)
	}
}

func TestSavingAuditShippingKeepsTheLastResult(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	s.SetAuditShipping(&models.AuditShipping{Enabled: true, Type: "http", Endpoint: "https://logs.example/"})
	s.recordShipResult(http.ErrHandlerTimeout, 7)
	before := s.auditShippingSnapshot()
	w := httptest.NewRecorder()
	handleAuditShippingPut(s)(w, httptest.NewRequest(http.MethodPut, "/api/settings/audit-shipping",
		strings.NewReader(`{"enabled":true,"type":"http","endpoint":"https://logs.example/","batch_size":50}`)))
	got := s.auditShippingSnapshot()
	if w.Code != 200 || got.BatchSize != 50 {
		t.Fatalf("not saved: %d %s", w.Code, w.Body)
	}
	if got.LastShipAt == "" || got.LastShipAt != before.LastShipAt || got.LastShipError != before.LastShipError || got.LastShipCount != 7 {
		t.Errorf("last result %q %q %d", got.LastShipAt, got.LastShipError, got.LastShipCount)
	}
}

func TestHTTPSAddress(t *testing.T) {
	for _, c := range [][3]string{
		{"kvm.example", ":8190", "https://kvm.example:8190"},
		{"kvm.example:8090", ":8190", "https://kvm.example:8190"},
		{"192.0.2.1:8090", "0.0.0.0:8190", "https://192.0.2.1:8190"},
		{"[2001:db8::1]:8090", ":8190", "https://[2001:db8::1]:8190"},
		{"[2001:db8::1]", "[::]:8190", "https://[2001:db8::1]:8190"},
	} {
		if got := httpsAddress(c[0], c[1]); got != c[2] {
			t.Errorf("%s, listener %s: %s, want %s", c[0], c[1], got, c[2])
		}
	}
}
