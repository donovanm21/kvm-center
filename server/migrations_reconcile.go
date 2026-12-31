package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"kvm-center/internal/models"
)

var (
	strandedPollInterval = 5 * time.Second
	// How long the destination may take to report a VM that has arrived.
	strandedArrivalGrace = time.Minute
)

const arrivedDetail = "The VM is on the destination host. The agent's own answer was lost."

const strandedTimeout = 90 * time.Minute

// reconcileStrandedMigrations follows the migrations that were running when
// the server stopped until each has ended. Nothing else does: the request or
// drain that started them is gone, and while a record says "running" both of
// its hosts refuse other migrations.
func reconcileStrandedMigrations(store *Store) {
	var stranded []*models.MigrationRecord
	for _, rec := range store.followedMigrations() {
		if rec != nil && store.migrationRunning(rec) {
			stranded = append(stranded, rec)
		}
	}
	followMigrations(serverContext(), store, stranded...)
}

// neverSent reports whether a request failed before the agent could get it.
// After any other error the agent may be at work on it.
func neverSent(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// followMigrations asks the agents until each migration has ended, or the
// server stops (ctx): then the records stay as they are for the next start.
func followMigrations(ctx context.Context, store *Store, stranded ...*models.MigrationRecord) {
	begun, idleSince := time.Now(), map[string]time.Time{}
	for len(stranded) > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(strandedPollInterval):
		}
		stranded = slices.DeleteFunc(stranded, func(rec *models.MigrationRecord) bool {
			return !store.migrationRunning(rec) || settleStrandedMigration(store, rec, begun, idleSince)
		})
	}
}

// settleStrandedMigration ends the record when its outcome is known. begun is
// when the server began to ask, idleSince when an agent first said it is done.
func settleStrandedMigration(store *Store, rec *models.MigrationRecord, begun time.Time, idleSince map[string]time.Time) bool {
	end := func(status, detail string) bool {
		log.Printf("migrations: reconciled %s as %s (vm=%s): %s", rec.ID, status, rec.VMName, detail)
		finalizeMigration(store, rec, status, detail)
		return true
	}
	s, err := readMigrationStatus(store, rec.SourceHost)
	if err != nil {
		if store.migrationArrived(rec, begun) {
			return end("complete", arrivedDetail)
		}
		// Right after a start the hosts have not reported their VMs yet, also
		// when the migration is long past its limit.
		if time.Since(time.Unix(rec.StartedAt, 0)) > strandedTimeout && time.Since(begun) >= strandedArrivalGrace {
			return end("failed", "The source agent cannot be reached; check on which host the VM is")
		}
		return false
	}
	// An old agent can tell us to wait, but its last terminal report
	// might be for a previous move of the same VM.
	if s.ID == "" && *s.Active && (s.VMName == rec.VMName || s.VMName == rec.VMUUID) {
		delete(idleSince, rec.ID)
		return false
	}
	if s.ID != "" && s.ID == rec.ID {
		if *s.Active {
			delete(idleSince, rec.ID)
			if s.Detail != "" { // live migrations report no progress here
				store.UpdateMigrationProgress(rec, s.Phase, s.Progress, s.Detail)
			}
			return false
		}
		switch s.Phase {
		case "complete":
			return end("complete", s.Detail)
		case "failed":
			return end("failed", cmp.Or(s.Error, s.Detail))
		}
	}
	// The agent is done with it but no longer knows the outcome: it forgets a
	// live migration at its end, and every migration when it restarts.
	if store.migrationArrived(rec, begun) {
		return end("complete", arrivedDetail)
	}
	if idleSince[rec.ID].IsZero() {
		idleSince[rec.ID] = time.Now()
	}
	if time.Since(idleSince[rec.ID]) < strandedArrivalGrace {
		return false
	}
	return end("failed", "Could not confirm migration. The VM might still be on the source and not on the destination. Check both hosts before retrying.")
}

type agentMigration struct {
	Active   *bool  `json:"active"`
	ID       string `json:"migration_id"`
	VMName   string `json:"vm_name"`
	Phase    string `json:"phase"`
	Progress int    `json:"progress"`
	Detail   string `json:"detail"`
	Error    string `json:"error"`
}

// readMigrationStatus asks an agent about its most recent migration.
func readMigrationStatus(store *Store, hostID string) (s agentMigration, err error) {
	addr := store.GetHostAgentAddr(hostID)
	if addr == "" {
		return s, errors.New("no agent address")
	}
	resp, err := store.newAgentClient(hostID, 3*time.Second).Get("http://" + addr + "/migrate-status")
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return s, fmt.Errorf("agent returned %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		return s, err
	}
	if s.Active == nil {
		return s, errors.New("agent omitted migration activity")
	}
	return s, nil
}

// Older manual moves may have a UUID only on the originating command.
func (s *Store) recoveryUUID(rec *models.MigrationRecord) string {
	l := s.commandLog
	if rec.VMUUID != "" || l == nil || rec.RequestID == "" {
		return rec.VMUUID
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[rec.RequestID]
	if e == nil || e.HostID != rec.SourceHost || e.VMName != rec.VMName || (e.Action != "MIGRATE" && e.Action != "OFFLINE_MIGRATE") {
		return ""
	}
	return e.VMUUID
}

// A paused copy and a VM still visible on the source are both normal
// during a transfer. Compare both inventories under the same lock.
func (s *Store) migrationArrived(rec *models.MigrationRecord, begun time.Time) bool {
	uuid := s.recoveryUUID(rec)
	if uuid == "" || rec.SourceHost == "" || rec.DestHost == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, host := range []string{rec.SourceHost, rec.DestHost} {
		at := s.inventoryReceived[host]
		if at.Before(begun) || time.Since(at) > 2*time.Minute || s.libvirtErrors[host] != "" {
			return false
		}
	}
	for _, vm := range s.vms[rec.SourceHost] {
		if vm != nil && strings.EqualFold(vm.UUID, uuid) {
			return false
		}
	}
	for _, vm := range s.vms[rec.DestHost] {
		if vm != nil && strings.EqualFold(vm.UUID, uuid) {
			return vm.State == models.VMRunning || vm.State == models.VMStopped && rec.Mode == "offline"
		}
	}
	return false
}
