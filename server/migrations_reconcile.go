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
	for _, rec := range store.GetMigrations() {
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
		if vmHasArrived(store, rec.VMName, rec.DestHost) {
			return end("complete", arrivedDetail)
		}
		// Right after a start the hosts have not reported their VMs yet, also
		// when the migration is long past its limit.
		if time.Since(time.Unix(rec.StartedAt, 0)) > strandedTimeout && time.Since(begun) >= strandedArrivalGrace {
			return end("failed", "The source agent cannot be reached; check on which host the VM is")
		}
		return false
	}
	// Agents that do not know the ID are matched by the VM's name.
	if s.ID == rec.ID || s.ID == "" && s.VMName == rec.VMName {
		if s.Active {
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
	if vmHasArrived(store, rec.VMName, rec.DestHost) {
		return end("complete", arrivedDetail)
	}
	if idleSince[rec.ID].IsZero() {
		idleSince[rec.ID] = time.Now()
	}
	if time.Since(idleSince[rec.ID]) < strandedArrivalGrace {
		return false
	}
	return end("failed", "Source agent reports no active migration and the VM is not on the destination — the transfer failed or was interrupted. Disk/record cleanup may be needed.")
}

type agentMigration struct {
	Active   bool   `json:"active"`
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
	return s, json.NewDecoder(resp.Body).Decode(&s)
}

// vmHasArrived checks the in-memory telemetry cache for the given VM on
// the given host. A paused one does not count: that is how the destination
// reports a VM whose live transfer is still running. Name compare is case-insensitive and tolerant of
// FQDN vs short host IDs.
func vmHasArrived(store *Store, vmName, hostID string) bool {
	if vmName == "" || hostID == "" {
		return false
	}
	wantHost := strings.ToLower(hostID)
	wantShort := strings.SplitN(wantHost, ".", 2)[0]
	wantVM := strings.ToLower(vmName)

	for _, h := range store.GetHosts() {
		if h == nil {
			continue
		}
		hid := strings.ToLower(h.ID)
		if hid != wantHost && strings.SplitN(hid, ".", 2)[0] != wantShort {
			continue
		}
		for _, vm := range store.GetVMs(h.ID) {
			if vm != nil && strings.ToLower(vm.Name) == wantVM && vm.State != models.VMPaused {
				return true
			}
		}
	}
	return false
}
