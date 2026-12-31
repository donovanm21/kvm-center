package main

import (
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestMigrationNamesakeIsNotArrival(t *testing.T) {
	s, _, _ := affinityStore(t)
	req := affinityRequest("192.0.2.3")
	s.commandLog.Record(&models.CommandLogEntry{RequestID: req.RequestID, Action: req.Action, VMUUID: req.VMUUID, VMName: req.VMName, HostID: req.HostID, Outcome: "pending"})
	rec := &models.MigrationRecord{ID: "move", RequestID: req.RequestID, VMName: req.VMName, SourceHost: req.HostID, DestHost: "target", Status: "running", StartedAt: time.Now().Unix()}
	s.AddMigration(rec)
	begun := time.Now()
	report := func(host, uuid, name, problem string) {
		t.Helper()
		p := &models.TelemetryPayload{HostID: host, Timestamp: time.Now(), LibvirtError: problem}
		if uuid != "" {
			p.VMs = []models.VM{{UUID: uuid, Name: name, HostID: host, State: models.VMRunning}}
		}
		if err := s.ApplyTelemetry(p); err != nil {
			t.Fatal(err)
		}
	}
	report("source", "", "", "")
	report("target", "another", "one", "")
	if settleStrandedMigration(s, rec, begun, map[string]time.Time{}) || theMigration(t, s).Status != "running" {
		t.Fatal("completed migration using another VM with the same name")
	}

	report("target", req.VMUUID, "renamed", "")
	if s.migrationArrived(rec, time.Now().Add(time.Second)) {
		t.Fatal("inventory older than recovery counted")
	}
	report("source", req.VMUUID, "one", "")
	if s.migrationArrived(rec, begun) {
		t.Fatal("the source still owns the VM")
	}
	report("source", "", "", "")
	report("target", "", "", "inventory unavailable")
	if s.migrationArrived(rec, begun) {
		t.Fatal("last known inventory counted during an outage")
	}
	report("target", req.VMUUID, "renamed", "")
	unknown := *rec
	unknown.RequestID = ""
	if s.migrationArrived(&unknown, begun) {
		t.Fatal("accepted a legacy move without an identity")
	}
	if !settleStrandedMigration(s, rec, begun, map[string]time.Time{}) || theMigration(t, s).Status != "complete" {
		t.Fatal("missed the actual VM after a rename")
	}
}

func TestRecoveryRequiresMatchingTransferResult(t *testing.T) {
	for _, response := range []string{
		`{"active":false,"phase":"complete","vm_name":"one"}`,
		`{"active":false,"phase":"complete","migration_id":"old","vm_name":"one"}`,
		`{"phase":"complete","migration_id":"this"}`,
	} {
		s, _, _ := affinityStore(t)
		refusingAgent(t, s, 200, "", response)
		rec := &models.MigrationRecord{ID: "this", VMName: "one", SourceHost: "source", DestHost: "target", Status: "running", StartedAt: time.Now().Unix()}
		s.AddMigration(rec)
		if settleStrandedMigration(s, rec, time.Now(), map[string]time.Time{}) {
			t.Errorf("accepted %s", response)
		}
	}
}

func TestNameOnlyMigrationCapturesIdentity(t *testing.T) {
	s, _, _ := affinityStore(t)
	rec := &models.MigrationRecord{ID: "move", VMName: "one", SourceHost: "source", DestHost: "target", Status: "running"}
	if err := s.startMigration(rec); err != nil {
		t.Fatal(err)
	}
	if rec.VMUUID != affinityRequest("").VMUUID {
		t.Fatal("missing source UUID")
	}
}
