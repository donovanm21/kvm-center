package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"kvm-center/internal/affinitypolicy"
	"kvm-center/internal/models"
)

// errHostNotFound is returned by store methods that key by host id —
// defined here so the maintenance-handler package uses a single
// sentinel rather than a string compare.
var errHostNotFound = errors.New("host not found")

// Host maintenance mode (v5.2). Operators toggle a host into
// "maintenance" before patching / rebooting / hardware work; the
// server then refuses:
//   - new VM creation targeting the host
//   - migrations whose destination is the host
// Migrations OFF the host remain allowed — draining is the point.
//
// The flag is advisory in the sense that the hvnode agent doesn't
// know about it (it keeps accepting commands the server sends); the
// server is the authoritative placement gate. We hoist the check
// into handleCommand for MIGRATE/OFFLINE_MIGRATE and into
// handleVMCreate for the new-VM path.

// handleMaintenanceEnter — POST /api/hosts/<id>/maintenance/enter
// Body (optional): {"reason":"patch kernel"}
func handleMaintenanceEnter(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		hostID := hostIDFromMaintenancePath(r.URL.Path)
		if hostID == "" {
			writeError(w, http.StatusBadRequest, "host id required")
			return
		}
		var body struct {
			Reason string `json:"reason"`
			Drain  bool   `json:"drain"`
			Mode   string `json:"mode"` // "live" | "offline"
		}
		_ = json.NewDecoder(r.Body).Decode(&body) // optional
		if body.Drain {
			// A drain migrates every VM of the host.
			if featureBlocked(w, store, "migrations", "VM migrations") {
				return
			}
			if !requestAllows(store, r, models.PermVMMigrate) {
				writeError(w, http.StatusForbidden, "draining a host needs the permission "+models.PermVMMigrate)
				return
			}
		}
		u := userFromRequest(r)
		actorID := ""
		if u != nil {
			actorID = u.ID
		}
		if err := store.SetHostMaintenance(hostID, true, actorID, body.Reason); err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		maintDetail := map[string]string{
			"reason": body.Reason, "drain": fmt.Sprintf("%v", body.Drain), "mode": body.Mode,
		}
		audit(store, r, AuditHostMaintEnter, "host/"+hostID, maintDetail, true, "")
		recordOperatorTask(store, r, AuditHostMaintEnter, "host/"+hostID, maintDetail, true, "")
		// Optional drain: kick off in the background so the HTTP caller
		// gets an immediate ack. Sequencing + per-VM target picking lives
		// in drainHost; the caller can watch progress through the normal
		// Migrations view.
		if body.Drain {
			mode := body.Mode
			if mode != "live" && mode != "offline" {
				mode = "live"
			}
			// Use the server-wide context so a clean shutdown stops the
			// drain mid-VM rather than leaving an orphan migration in flight.
			wanted := store.beginDrain(hostID)
			store.goWork("maintenance-drain", func() { drainHost(serverContext(), store, hostID, mode, wanted) })
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// beginDrain makes this the host's drain. The returned function reports
// whether it still is: not after the host left maintenance, and not after
// another drain of the host was started.
func (s *Store) beginDrain(hostID string) func() bool {
	mine := new(int)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.drains == nil {
		s.drains = map[string]*int{}
	}
	s.drains[hostID] = mine
	return func() bool {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return s.drains[hostID] == mine
	}
}

// migratingFrom reports whether a migration from this host is under way.
func (s *Store) migratingFrom(hostID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.ContainsFunc(s.migrations, func(m *models.MigrationRecord) bool {
		return m != nil && m.SourceHost == hostID && !isTerminalMigration(m.Status)
	})
}

// drainWait is how often a drain looks whether the host's migration has ended.
var drainWait = 2 * time.Second

// drainHost migrates every running VM off `hostID`, one at a time, in
// the chosen mode, while the drain is wanted. Sequential because the
// concurrency gate in handleCommand refuses overlapping migrations on the
// same source, and that's the right call for a homelab fleet where bandwidth
// and CPU are precious. Skips VMs whose target can't be picked (no eligible
// host) and keeps going; surfaces every outcome via audit + the
// Migrations view.
func drainHost(ctx context.Context, store *Store, sourceID, mode string, wanted func() bool) {
	log.Printf("drain: starting on %s mode=%s", sourceID, mode)
	for _, planned := range store.GetVMs(sourceID) {
		for wanted() && ctx.Err() == nil && store.migratingFrom(sourceID) {
			select {
			case <-ctx.Done():
			case <-time.After(drainWait):
			}
		}
		if ctx.Err() != nil || !wanted() || store.GetFeatures().DisableMigrations {
			log.Printf("drain: %s ended early, the remaining VMs stay", sourceID)
			return
		}
		// It can have moved, stopped or been deleted since the drain began.
		var vm *models.VM
		for _, now := range store.GetVMs(sourceID) {
			if now.UUID == planned.UUID {
				vm = now
			}
		}
		if vm == nil || string(vm.State) != "running" && mode == "live" {
			continue
		}
		target, placementReason := pickDrainTargetReason(store, sourceID, vm)
		if target == nil {
			auditSystem(store, AuditMigrationStart, "vm/"+vm.UUID, map[string]string{
				"reason": "drain", "source": sourceID, "skipped": placementReason,
			}, false, placementReason)
			continue
		}
		if err := drainOneVM(ctx, store, sourceID, vm, target, mode); err != nil {
			if ctx.Err() != nil {
				continue // the server stops, which says nothing about the VM
			}
			log.Printf("drain: %s → %s failed: %v", vm.Name, target.ID, err)
			auditSystem(store, AuditMigrationStart, "vm/"+vm.UUID, map[string]string{
				"reason": "drain", "source": sourceID, "dest": target.ID, "mode": mode,
			}, false, err.Error())
			continue
		}
		auditSystem(store, AuditMigrationStart, "vm/"+vm.UUID, map[string]string{
			"reason": "drain", "source": sourceID, "dest": target.ID, "mode": mode,
		}, true, "")
	}
	log.Printf("drain: %s complete", sourceID)
}

// pickDrainTarget returns the least-loaded online host that's not the
// source and not in maintenance. Load = current memory usage %; ties
// broken by CPU usage. Returns nil when no candidate exists.
func pickDrainTarget(store *Store, sourceID string, vm *models.VM) *models.Host {
	h, _ := pickDrainTargetReason(store, sourceID, vm)
	return h
}
func pickDrainTargetReason(store *Store, sourceID string, vm *models.VM) (*models.Host, string) {
	reason := "no eligible destination host"

	hosts := store.GetHosts()
	var best *models.Host
	for _, h := range hosts {
		if h.ID == sourceID || h.MaintenanceMode {
			continue
		}
		if h.Status != models.HostOnline {
			continue
		}
		if store.affinityActive() {
			if vm == nil {
				reason = "affinity requires a VM identity"
				continue
			}
			store.mu.RLock()
			_, err := store.affinityViewLocked(affinitypolicy.Reservation{RequestID: "drain-preview", UUID: vm.UUID, Name: vm.Name, Source: sourceID, Destination: h.ID, DestinationAddress: h.IP}, time.Now())
			store.mu.RUnlock()
			if err != nil {
				reason = err.Error()
				continue
			}
		}
		if best == nil {
			cp := *h
			best = &cp
			continue
		}
		if h.MemUsage < best.MemUsage || (h.MemUsage == best.MemUsage && h.CPUUsage < best.CPUUsage) {
			cp := *h
			best = &cp
		}
	}
	return best, reason
}

// agentRefusal returns why an agent did not carry out a command, or "".
func agentRefusal(status int, body []byte) string {
	var a struct {
		Success *bool  `json:"success"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &a)
	if status < 400 && (a.Success == nil || *a.Success) {
		return ""
	}
	if a.Message = cmp.Or(a.Message, a.Error); a.Message == "" {
		a.Message = strings.TrimSpace(string(body))
	}
	if a.Message == "" {
		a.Message = fmt.Sprintf("agent replied %d", status)
	}
	return a.Message
}

// drainOneVM kicks the agent's MIGRATE/OFFLINE_MIGRATE for a single
// VM and waits for the terminal state. Mirrors the bookkeeping
// handleCommand does so the migration appears in the Migrations view
// and SSE clients see live progress.
func drainOneVM(ctx context.Context, store *Store, sourceID string, vm *models.VM, dest *models.Host, mode string) error {
	agentAddr := store.GetHostAgentAddr(sourceID)
	if agentAddr == "" {
		return errors.New("source host has no agent address")
	}
	if e := store.commandLog.Inflight(sourceID, vm.UUID, vm.Name); e != nil {
		return errors.New("another action is in flight for this VM: " + e.Action)
	}
	action := "MIGRATE"
	if mode == "offline" {
		action = "OFFLINE_MIGRATE"
	}
	if action == "MIGRATE" {
		if err := store.liveMigrationSource(models.APICommandRequest{HostID: sourceID, VMUUID: vm.UUID, VMName: vm.Name}, time.Now()); err != nil {
			return err
		}
	}

	q := affinitypolicy.Reservation{RequestID: NewRequestID(), UUID: vm.UUID, Name: vm.Name, Source: sourceID, Destination: dest.ID, DestinationAddress: dest.IP}
	warnings, lease, err := store.reserveAffinity(q)
	if err != nil {
		return err
	}
	defer func() {
		if err := lease.abortPrepared(); err != nil {
			log.Printf("affinity abort: %v", err)
		}
	}()
	if len(warnings) > 0 {
		auditSystem(store, AuditMigrationStart, "vm/"+vm.UUID, map[string]string{"affinity_warnings": strings.Join(warnings, "; "), "via": "drain"}, true, "")
	}
	if err := store.recheckAffinity(q); err != nil {
		return err
	}
	if err := lease.dispatchPossible(); err != nil {
		return err
	}
	rec := &models.MigrationRecord{
		ID:         fmt.Sprintf("drain-%s-%d", vm.Name, time.Now().UnixNano()),
		VMName:     vm.Name,
		SourceHost: sourceID,
		DestHost:   dest.ID,
		Mode:       mode,
		Status:     "running",
		StartedAt:  time.Now().Unix(),
		Phase:      "starting",
	}
	store.AddMigration(rec)

	// v5.60.2 — issue a migration grant the way handleCommand does
	// so the destination agent's libvirt hook can validate the
	// inbound migrate. Pre-v5.60.2 drainOneVM sent a bare MIGRATE
	// without grant; the dest agent's qemu hook refused → 500. Use
	// TLS transport when both hosts are mtls_ready, fall through to
	// SSH otherwise (no grant needed for the SSH path — the qemu
	// hook only enforces grants on the TLS path).
	// v5.60.7 — pass `copy_storage=true` so the agent invokes virsh
	// migrate with --copy-storage-all. Without it libvirt refuses
	// "Unsafe migration: Migration without shared storage is unsafe"
	// because homelab fleets don't share VM disks (per-host qcow2 on
	// local /var/lib/libvirt/images). Operator-driven MIGRATE has
	// always sent this from the request body; drainOneVM hand-built
	// `params` and skipped it — same architectural smell as the
	// v5.60.2 grant fix.
	// v5.60.18 — close the remaining drainOneVM-vs-handleCommand
	// defaults drift. Three prior bugs (grant v5.60.2, copy_storage
	// v5.60.7, missing strict_host_key noted by v5.60.18 audit) all
	// traced to drainOneVM hand-building params instead of routing
	// through handleCommand. Full extraction of buildMigrationCommand
	// is on the deferred-architectural list; for now close the
	// specific gaps + use the same HostMTLSReady() check handleCommand
	// uses (the prior hypervisorHasActiveCert() was a parallel impl
	// that could disagree at the margins).
	params := map[string]string{"destination": dest.IP, "copy_storage": "true", "migration_id": rec.ID}
	if store.GetFeatures().SSHStrictHostKeyChecking {
		params["strict_host_key"] = "yes"
	}
	srcMTLS := store.HostMTLSReady(sourceID)
	dstMTLS := store.HostMTLSReady(dest.ID)
	if srcMTLS && dstMTLS {
		params["migration_transport"] = "tls"
		modeLabel := "live"
		if action == "OFFLINE_MIGRATE" {
			modeLabel = "offline"
		}
		if serverGrantSigner != nil {
			if envelope, grant, gerr := serverGrantSigner.Issue(sourceID, dest.ID, vm.UUID, vm.Name, modeLabel); gerr == nil {
				params["grant"] = envelope
				params["destination_agent_port"] = store.GetHostAgentPort(dest.ID)
				auditSystem(store, AuditMigrationGrantIssue, "vm/"+vm.UUID, map[string]string{
					"grant_id": grant.ID, "src": grant.Source, "dst": grant.Dest, "mode": grant.Mode,
					"via": "drain",
				}, true, "")
			} else {
				log.Printf("drain: grant issue failed for %s→%s vm=%s: %v", sourceID, dest.ID, vm.Name, gerr)
			}
		}
	} else {
		// SSH path — match handleCommand's explicit migration_transport
		// so the agent doesn't fall through default-selection logic.
		params["migration_transport"] = "ssh"
	}
	body, _ := json.Marshal(models.CommandRequest{
		RequestID: q.RequestID,
		Action:    action,
		VMName:    vm.Name,
		VMUUID:    vm.UUID,
		Params:    params,
	})
	// Bound the migration call with a context-based deadline so a
	// caller-cancellation (e.g. server shutdown) propagates promptly
	// instead of waiting for the full 30 min Client.Timeout floor.
	reqCtx, reqCancel := context.WithTimeout(ctx, 30*time.Minute)
	defer reqCancel()
	// Timeout 0 (no Client deadline) preserves prior &http.Client{}
	// behaviour — the 30 min request context is the real bound.
	client := store.newAgentClient(sourceID, 0)
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://"+agentAddr+"/command", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if err := store.recheckAffinity(q); err != nil {
		return err
	}
	if store.affinityActive() && store.GetHostAgentAddr(sourceID) != agentAddr {
		return errors.New("affinity source address changed before dispatch")
	}
	resp, err := client.Do(req)
	if err != nil {
		if neverSent(err) {
			finalizeMigration(store, rec, "failed", "agent unreachable: "+err.Error())
			return err
		}
		// The agent goes on without us. If it is the server that stops, the
		// record stays, and the next start follows it.
		log.Printf("drain: %s: lost the agent's answer, following its status: %v", vm.Name, err)
		followMigrations(ctx, store, rec)
		if rec.Status == "complete" {
			return nil
		}
		if rec.Error != "" {
			return errors.New(rec.Error)
		}
		return err
	}
	defer resp.Body.Close()

	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	refusal := agentRefusal(resp.StatusCode, answer)
	if action == "OFFLINE_MIGRATE" {
		if refusal != "" {
			finalizeMigration(store, rec, "failed", refusal)
			return errors.New(refusal)
		}
		// Async on the agent. Block here until the poller marks it
		// terminal so the next VM in the drain queue doesn't trip the
		// concurrent-migration gate.
		pollMigrationStatus(store, rec, agentAddr)
		if rec.Status != "complete" {
			return errors.New(rec.Error)
		}
		return nil
	}
	// Live migrations are synchronous in the agent; status is the
	// HTTP outcome.
	if refusal != "" {
		finalizeMigration(store, rec, "failed", refusal)
		return errors.New(refusal)
	}
	var done struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(answer, &done)
	finalizeMigration(store, rec, "complete", cmp.Or(done.Message, "live drain migration finished"))
	return nil
}

// handleMaintenanceExit — POST /api/hosts/<id>/maintenance/exit
func handleMaintenanceExit(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		hostID := hostIDFromMaintenancePath(r.URL.Path)
		if hostID == "" {
			writeError(w, http.StatusBadRequest, "host id required")
			return
		}
		if err := store.SetHostMaintenance(hostID, false, "", ""); err != nil {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		audit(store, r, AuditHostMaintExit, "host/"+hostID, nil, true, "")
		recordOperatorTask(store, r, AuditHostMaintExit, "host/"+hostID, nil, true, "")
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// hostIDFromMaintenancePath pulls "X" out of /api/hosts/X/maintenance/(enter|exit).
func hostIDFromMaintenancePath(p string) string {
	const prefix = "/api/hosts/"
	if !strings.HasPrefix(p, prefix) {
		return ""
	}
	rest := p[len(prefix):]
	// rest = "<id>/maintenance/(enter|exit)"
	i := strings.Index(rest, "/maintenance/")
	if i <= 0 {
		return ""
	}
	return rest[:i]
}

// SetHostMaintenance flips the flag, captures provenance, and
// publishes an inventory event so the UI refreshes host cards.
func (s *Store) SetHostMaintenance(hostID string, on bool, actor, reason string) error {
	s.mu.Lock()
	h, ok := s.hosts[hostID]
	if !ok {
		s.mu.Unlock()
		return errHostNotFound
	}
	h.MaintenanceMode = on
	if on {
		h.MaintenanceEnteredAt = time.Now().UTC()
		h.MaintenanceBy = actor
		h.MaintenanceReason = reason
	} else {
		delete(s.drains, hostID)
		h.MaintenanceEnteredAt = time.Time{}
		h.MaintenanceBy = ""
		h.MaintenanceReason = ""
	}
	s.mu.Unlock()
	s.hub.Publish(EventInventory, map[string]any{"host_id": hostID})
	s.AsyncSave()
	return nil
}

// IsHostInMaintenance is the fast gate used by placement-check code.
// Under RLock so command handlers can call it on every mutation without
// contending.
func (s *Store) IsHostInMaintenance(hostID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.hosts[hostID]
	return ok && h.MaintenanceMode
}
