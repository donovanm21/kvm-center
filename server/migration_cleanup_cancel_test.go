package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

func TestCancelDuringCleanupDoesNotClaimDiskRemoval(t *testing.T) {
	s, _ := migrationFixture(t)
	s.AddMigration(&models.MigrationRecord{ID: "m", VMName: "web", SourceHost: "source", Mode: "offline", Status: "running", Phase: "cleanup"})
	w := httptest.NewRecorder()
	handleCancelMigration(s)(w, httptest.NewRequest(http.MethodPost, "/api/migrations/cancel?id=m", nil))
	if m := s.GetMigrations()[0]; w.Code != http.StatusConflict || m.Status != "running" || m.Phase != "cleanup" {
		t.Fatalf("response %d, migration %s/%s", w.Code, m.Status, m.Phase)
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.Error, "too late to cancel") || !strings.Contains(body.Error, "destination") || strings.Contains(body.Error, "removed") {
		t.Errorf("cleanup is still in progress, got %q", body.Error)
	}
}
