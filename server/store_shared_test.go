package main

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// What the store hands out must not change behind the reader's back. These
// tests say something only with the race detector, which CI uses.
func TestMigrationIsFollowedByPollerAndStream(t *testing.T) {
	s := newTestStore(t)
	rec := &models.MigrationRecord{ID: "m1", Status: "running", StartedAt: time.Now().Unix()}
	s.AddMigration(rec)
	var both sync.WaitGroup
	for range 2 {
		both.Go(func() {
			for i := range 50 {
				s.UpdateMigrationProgress(rec, "copy", i, "")
			}
			s.FinalizeMigration(rec, "complete", "")
		})
	}
	both.Wait()
}

func TestHostIsReadWhileItReports(t *testing.T) {
	s := newTestStore(t)
	report := func(key string) {
		_ = s.ApplyTelemetry(&models.TelemetryPayload{HostID: "hv1", SSHHostKeys: []string{key}, Timestamp: time.Now()})
	}
	report("ssh-ed25519 A")
	h := s.GetHosts()[0]
	var writer sync.WaitGroup
	writer.Go(func() { report("ssh-ed25519 B") })
	_, _ = json.Marshal(h)
	writer.Wait()
	if h.SSHHostKeys[0] != "ssh-ed25519 A" {
		t.Errorf("a copy of the host changed to %q", h.SSHHostKeys[0])
	}
}
