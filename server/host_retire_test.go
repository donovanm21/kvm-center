package main

// Tests for the v5.54.0 host-retire deny-list. The retire flow has
// two halves — calling the agent (covered manually) and the
// deny-list guard that prevents telemetry from re-creating the row.
// These tests pin the guard semantics.

import (
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestStore_RetireAndUnretire(t *testing.T) {
	s := newTestStore(t)
	if s.IsHostRemoved("host99.example.com") {
		t.Fatal("fresh store should not have any removed hosts")
	}
	s.MarkHostRemoved("host99.example.com", "u1", "decom")
	if !s.IsHostRemoved("host99.example.com") {
		t.Error("MarkHostRemoved did not mark the host as removed")
	}
	// Short-form should also match the FQDN-keyed entry.
	if !s.IsHostRemoved("host99") {
		t.Error("short-form lookup didn't match FQDN deny-list entry")
	}
	if !s.UnmarkHostRemoved("host99.example.com") {
		t.Error("UnmarkHostRemoved returned false for an existing entry")
	}
	if s.IsHostRemoved("host99.example.com") {
		t.Error("entry still present after UnmarkHostRemoved")
	}
}

func TestStore_RetireShortFormMatchesFQDNEntry(t *testing.T) {
	// Retired by short-form; FQDN telemetry should also be rejected.
	s := newTestStore(t)
	s.MarkHostRemoved("host99", "u1", "")
	if !s.IsHostRemoved("host99.example.com") {
		t.Error("FQDN telemetry should be rejected when short-form is in deny-list")
	}
	if !s.UnmarkHostRemoved("host99.example.com") {
		t.Error("UnmarkHostRemoved by FQDN should clear a short-form entry")
	}
	if s.IsHostRemoved("host99") {
		t.Error("short-form lookup should be clear after FQDN unretire")
	}
}

func TestStore_ListRemovedHosts_SnapshotIsDefensiveCopy(t *testing.T) {
	s := newTestStore(t)
	s.MarkHostRemoved("host99", "u1", "decom")
	snap := s.ListRemovedHosts()
	if len(snap) != 1 {
		t.Fatalf("expected 1 removed host, got %d", len(snap))
	}
	// Mutating the snapshot must not affect the store.
	snap[0].Reason = "tampered"
	again := s.ListRemovedHosts()
	if again[0].Reason != "decom" {
		t.Errorf("snapshot mutation leaked into store: got %q", again[0].Reason)
	}
}

func TestStore_RetirementUpdatePreservesSpellingAndExactUnretire(t *testing.T) {
	s := newTestStore(t)
	s.MarkHostRemoved("Retired.Example", "actor", "old")
	s.MarkHostRemoved("retired.example", "actor", "edited")
	rows := s.ListRemovedHosts()
	if len(rows) != 1 || rows[0].HostID != "Retired.Example" || rows[0].Reason != "edited" {
		t.Fatal("retained retirement spelling lost")
	}
	s.MarkHostRemoved("retired.other", "actor", "other")
	if s.UnmarkHostRemoved("retired") {
		t.Fatal("ambiguous short identity deleted a domain record")
	}
	if !s.UnmarkHostRemoved("retired.example") || !s.IsHostRemoved("retired.other") {
		t.Fatal("exact unretire changed distinct identity")
	}
}

// Two full names are two hosts, whatever they have in common.
func TestStore_RetiringAHostLeavesItsNamesakesAlone(t *testing.T) {
	for retired, others := range map[string][]string{
		"hv1.site-a.test": {"hv1.site-b.test", "hv1.site-a.test.example", "hv10.site-a.test", "hv10"},
		"192.0.2.5":       {"192.0.2.6", "192.0.3.5"},
		"hv1":             {"hv10", "hv10.site-a.test"},
	} {
		s := newTestStore(t)
		s.MarkHostRemoved(retired, "u1", "")
		s.saveWG.Wait() // the save reads what the test writes below
		for _, id := range others {
			if s.IsHostRemoved(id) {
				t.Errorf("%s counts as retired with %s", id, retired)
			}
			s.hypervisorCerts[id] = &models.HypervisorCert{HostID: id}
		}
		if got := s.certsOfHost(retired); len(got) != 0 {
			t.Errorf("retiring %s takes the certificates of %v", retired, got)
		}
		s.hosts["it"] = &models.Host{ID: others[0]}
		s.vms[others[0]] = []*models.VM{{Name: "web", UUID: "id", State: models.VMRunning}}
		now := time.Now()
		s.inventoryReceived = map[string]time.Time{"src": now, retired: now, others[0]: now}
		rec := &models.MigrationRecord{VMName: "web", VMUUID: "id", SourceHost: "src", DestHost: others[0]}
		if !s.migrationArrived(rec, now) {
			t.Fatal("VM missing on its actual host")
		}
		rec.DestHost = retired
		if s.migrationArrived(rec, now) {
			t.Errorf("a VM on %s counts as one on %s", others[0], retired)
		}
	}
}
