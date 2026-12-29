package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"kvm-center/internal/models"
)

type unreachableBackend struct{ Backend }

func (unreachableBackend) Info(context.Context) BackendInfo {
	return BackendInfo{Type: "mongo", Error: "no reachable servers"}
}

// Containers are restarted by this probe, which helps only when the server
// itself is in trouble.
func TestLivenessDoesNotDependOnTheHypervisors(t *testing.T) {
	forget := func() {
		healthCache.mu.Lock()
		healthCache.value = nil
		healthCache.mu.Unlock()
	}
	t.Cleanup(forget)
	probe := func(s *Store) (int, map[string]string) {
		forget()
		w := httptest.NewRecorder()
		handleHealth(s, nil, nil, nil)(w, httptest.NewRequest(http.MethodGet, "/health", nil))
		var body map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	s := newTestStore(t)
	s.hosts["hv1"] = &models.Host{ID: "hv1", Status: models.HostOffline}
	if code, body := probe(s); code != http.StatusOK || body["status"] != "ok" || body["overall"] != "red" {
		t.Errorf("with a hypervisor offline: %d %v", code, body)
	}
	s.backend = unreachableBackend{s.backend}
	if code, body := probe(s); code != http.StatusServiceUnavailable || body["status"] != "down" {
		t.Errorf("without a database: %d %v", code, body)
	}
}
