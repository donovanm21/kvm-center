package main

// Object-level concurrency control (v5.48.1 PR-3c).
//
// Refuses a second mutating /api/command call against the same VM
// while another is in flight. Returns 409 Conflict with the
// conflicting request_id so the SPA can disable the button + link
// to the in-flight task in Recent Tasks.
//
// Conflict matrix is permissive on purpose: any pending row on
// the same target counts. Pre-v5.48 we had no per-target locking
// at all and the failure mode was "operator clicks STOP twice;
// libvirtd refuses the second; SPA shows confusing error". With
// 409 the SPA shows a clear "an action is already in flight"
// message + the conflicting task's progress.

import (
	"fmt"
	"strings"

	"kvm-center/internal/models"
)

// Admit records a command unless another one is pending for the same VM, which
// is then returned as conflict and nothing is recorded. Both happen in one
// step, so of two commands that arrive together only one is accepted. A
// request_id that is known already is a retry and never a conflict.
func (l *CommandLog) Admit(entry *models.CommandLogEntry) (existing *models.CommandLogEntry, replay bool, conflict *models.CommandLogEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, known := l.entries[entry.RequestID]; !known {
		if conflict = l.inflightLocked(entry); conflict != nil {
			return nil, false, conflict
		}
	}
	existing, replay = l.recordLocked(entry)
	return existing, replay, nil
}

// Inflight returns the pending command for a VM, or nil.
func (l *CommandLog) Inflight(hostID, vmUUID, vmName string) *models.CommandLogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inflightLocked(&models.CommandLogEntry{HostID: hostID, VMUUID: vmUUID, VMName: vmName})
}

func (l *CommandLog) inflightLocked(entry *models.CommandLogEntry) *models.CommandLogEntry {
	for _, e := range l.entries {
		if e.Outcome == "pending" && sameTarget(e, entry) {
			cp := *e
			return &cp
		}
	}
	return nil
}

// sameTarget compares UUIDs. Only a command without one is matched by name,
// and then on the same host: VMs on two hosts can have the same name.
func sameTarget(a, b *models.CommandLogEntry) bool {
	if a.VMUUID != "" && b.VMUUID != "" {
		return strings.EqualFold(a.VMUUID, b.VMUUID)
	}
	return a.VMName != "" && a.VMName == b.VMName && strings.EqualFold(a.HostID, b.HostID)
}

// migrationOf returns the running migration of a VM, seen from either of its
// hosts, or nil. An offline migration has no pending command: the agent
// answers when it begins. Those of a drain have no command at all.
func (s *Store) migrationOf(hostID, vmName string) *models.MigrationRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.migrations {
		if m != nil && m.VMName == vmName && !isTerminalMigration(m.Status) &&
			(strings.EqualFold(m.SourceHost, hostID) || strings.EqualFold(m.DestHost, hostID)) {
			cp := *m
			return &cp
		}
	}
	return nil
}

func beingMigrated(m *models.MigrationRecord) string {
	return fmt.Sprintf("%s is being migrated from %s to %s; wait for the end of the migration or cancel it", m.VMName, m.SourceHost, m.DestHost)
}

// startMigration adds the record of a migration unless one is running from the
// same source or to the same destination. The agent handles one offline
// migration at a time, and live ones slow each other down.
func (s *Store) startMigration(rec *models.MigrationRecord) error {
	s.mu.Lock()
	for _, m := range s.migrations {
		if m == nil || m.Status != "running" {
			continue
		}
		where := ""
		if m.SourceHost == rec.SourceHost {
			where = "on source host " + rec.SourceHost
		} else if rec.DestHost != "" && m.DestHost == rec.DestHost {
			where = "targeting " + rec.DestHost
		}
		if where != "" {
			s.mu.Unlock()
			return fmt.Errorf("a migration is already in progress %s (vm=%s, phase=%s) — wait for it to finish before starting another", where, m.VMName, m.Phase)
		}
	}
	// Capture name-only requests before the source loses the VM.
	if rec.VMUUID == "" && rec.VMName != "" {
		for _, vm := range s.vms[rec.SourceHost] {
			if vm != nil && vm.Name == rec.VMName {
				rec.VMUUID = vm.UUID
				break
			}
		}
	}
	s.addMigrationLocked(rec)
	s.mu.Unlock()
	s.hub.Publish(EventMigration, map[string]any{"id": rec.ID, "status": rec.Status})
	return nil
}
