package main

// Host + VM + storage accessor methods on *Store — split out of
// store.go in v5.38.0 (P2 #2 part 2). Pure move; no behaviour
// change. Methods stay on *Store; this file is purely a logical
// grouping. Includes the phantom-host pruner since it operates on
// the same surface.

import (
	"cmp"
	"log"
	"math"
	"net"
	"slices"
	"strings"
	"time"

	"kvm-center/internal/models"
)

// GetHosts returns a snapshot of all hosts, with offline detection applied.
func (s *Store) GetHosts() []*models.Host {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]*models.Host, 0, len(s.hosts))
	for _, h := range s.hosts {
		cp := *h
		if time.Since(h.LastSeen) > hostOfflineAfter {
			cp.Status = models.HostOffline
		}
		cp.MTLSReady = s.hypervisorHasActiveCert(h.ID)
		out = append(out, &cp)
	}
	return out
}

// hostsWithoutLibvirt lists the online hosts whose last report came without
// VMs, and why.
func (s *Store) hostsWithoutLibvirt() map[string]string {
	out := map[string]string{}
	for _, h := range s.GetHosts() {
		s.mu.RLock()
		reason := s.libvirtErrors[h.ID]
		s.mu.RUnlock()
		if reason != "" && h.Status == models.HostOnline {
			out[h.ID] = reason
		}
	}
	return out
}

// DeleteHost removes the host record along with every associated VM,
// storage pool, host-metrics ring, and enrolment cert. Physical VMs
// on the hypervisor are not touched — this just drops the server's
// inventory entries so the host can be cleanly re-enrolled (or walked
// away from). Returns true if a record was removed. Uses short+FQDN
// matching because certs are keyed by both.
func (s *Store) DeleteHost(id string) bool {
	s.mu.Lock()
	removed := false
	if _, ok := s.hosts[id]; ok {
		delete(s.hosts, id)
		removed = true
	}
	delete(s.vms, id)
	delete(s.inventoryReceived, id)
	delete(s.storage, id)
	delete(s.hostMetrics, id)
	delete(s.telemetryIdentity, id)
	for _, cid := range s.certsOfHost(id) {
		delete(s.hypervisorCerts, cid)
	}
	s.mu.Unlock()
	if removed {
		s.AsyncSave()
	}
	return removed
}

// certsOfHost lists the cert entries of a host, under its short and its full
// name: we've historically issued under both shapes depending on how an agent
// registered. An entry that belongs to another host on record is left out.
// The caller holds s.mu.
func (s *Store) certsOfHost(id string) []string {
	var out []string
	for cid := range s.hypervisorCerts {
		_, other := s.hosts[cid]
		if strings.EqualFold(cid, id) || !other && maySameHost(cid, id) {
			out = append(out, cid)
		}
	}
	return out
}

// revokeCertsOfHost publishes the certificates of a host that is retired.
func (s *Store) revokeCertsOfHost(id string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.publishRevoked(append(s.certsOfHost(id), id)...)
}

// hypervisorHasActiveCert — caller holds s.mu (read lock ok).
//
// Caveat: time.Time zero round-tripped through Mongo comes back as
// time.Unix(-62135596800,0) which has non-zero wall/ext, so IsZero()
// reports false for an un-revoked cert loaded from the DB. Check the
// year instead — anything year<1000 means "no revocation recorded".
func (s *Store) hypervisorHasActiveCert(hostID string) bool {
	c, ok := s.hypervisorCerts[hostID]
	if !ok {
		return false
	}
	if c.RevokedAt.Year() > 1 {
		return false
	}
	return time.Now().Before(c.NotAfter)
}

// HostMTLSReady is the exported variant used by migration routing.
func (s *Store) HostMTLSReady(hostID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hypervisorHasActiveCert(hostID)
}

// GetHost returns a single host by ID, or nil if not found.
func (s *Store) GetHost(id string) *models.Host {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.hosts[id]
	if !ok {
		return nil
	}
	cp := *h
	if time.Since(h.LastSeen) > hostOfflineAfter {
		cp.Status = models.HostOffline
	}
	cp.MTLSReady = s.hypervisorHasActiveCert(h.ID)
	return &cp
}

// ApplyVMFieldUpdates merges agent-supplied post-edit field values
// into the in-memory VM record so the SPA sees them immediately
// after an EDIT_VM / CHANGE_MEDIA command — no waiting for the
// 30 s telemetry tick. Keys recognised: cpu_count, mem_total_mb,
// boot_dev, cpu_mode, video_model, autostart. Unknown keys
// ignored. Match by UUID preferred; falls back to name on the
// same host.
func (s *Store) ApplyVMFieldUpdates(hostID, vmUUID, vmName string, fields map[string]any) {
	if len(fields) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vms, ok := s.vms[hostID]
	if !ok {
		return
	}
	for _, v := range vms {
		if v == nil {
			continue
		}
		match := (vmUUID != "" && strings.EqualFold(v.UUID, vmUUID)) ||
			(vmUUID == "" && v.Name == vmName)
		if !match {
			continue
		}
		for k, raw := range fields {
			switch k {
			case "cpu_count":
				if n, ok := toInt(raw); ok {
					v.CPUCount = n
				}
			case "mem_total_mb":
				if n, ok := toInt64(raw); ok {
					v.MemTotalMB = uint64(n)
				}
			case "boot_dev":
				if s, ok := raw.(string); ok {
					v.BootDev = s
				}
			case "cpu_mode":
				if s, ok := raw.(string); ok {
					v.CPUMode = s
				}
			case "video_model":
				if s, ok := raw.(string); ok {
					v.VideoModel = s
				}
			case "autostart":
				if b, ok := raw.(bool); ok {
					v.Autostart = b
				}
			}
		}
		break
	}
	s.AsyncSave()
	if s.hub != nil {
		s.hub.Publish(EventInventory, map[string]any{"host_id": hostID})
	}
}

// ApplyVMMetricSample merges a live gRPC metric frame into the VM record
// so the SPA's inventory cache reflects CPU/mem within ~3 s instead of
// waiting for the 15 s telemetry tick. Stopped VMs are skipped — a
// metrics frame for a non-running VM is stale by definition and would
// resurrect the phantom-usage bug fixed in v5.27.10.
func (s *Store) ApplyVMMetricSample(hostID, vmUUID string, cpu float64, memMB int64) {
	if vmUUID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vms, ok := s.vms[hostID]
	if !ok {
		return
	}
	for _, v := range vms {
		if v == nil || !strings.EqualFold(v.UUID, vmUUID) {
			continue
		}
		if v.State != models.VMRunning {
			return
		}
		if cpu >= 0 && !math.IsInf(cpu, 1) { // JSON has no infinity
			v.CPUUsage = cpu
		}
		if memMB > 0 {
			v.MemUsageMB = uint64(memMB)
		}
		return
	}
}

// toInt / toInt64: JSON numbers decode as float64 when the target
// is `any`. Convert carefully so we don't lose precision or silently
// accept strings.
func toInt(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	}
	return 0, false
}

func toInt64(v any) (int64, bool) {
	switch t := v.(type) {
	case float64:
		return int64(t), true
	case int:
		return int64(t), true
	case int64:
		return t, true
	}
	return 0, false
}

// GetVMs returns all VMs. Pass hostID="" for all hosts. The order is the same
// each time: where two hosts list the same VM, the entry that GetVMByUUID
// chooses comes first, so a client that takes the first one agrees with it.
func (s *Store) GetVMs(hostID string) []*models.VM {
	s.mu.RLock()
	defer s.mu.RUnlock()

	now := time.Now()
	type entry struct {
		vm   *models.VM
		host string
		rank int
	}
	var entries []entry
	for host, vms := range s.vms {
		if hostID != "" && host != hostID {
			continue
		}
		for _, v := range vms {
			entries = append(entries, entry{v, host, s.vmRankLocked(host, v)})
		}
	}
	slices.SortStableFunc(entries, func(a, b entry) int {
		return cmp.Or(cmp.Compare(b.rank, a.rank), cmp.Compare(a.host, b.host))
	})
	var out []*models.VM
	for _, e := range entries {
		out = append(out, s.guestVMView(e.vm, now))
	}
	return out
}

// GetVMByUUID looks up a single VM across every host. Case-insensitive
// UUID compare. Returns nil when the UUID isn't present in any host's
// cached inventory. Used by GET /api/vms/{uuid} — previously callers
// had to pull /api/vms and filter client-side (v5.33.7).
func (s *Store) GetVMByUUID(uuid string) *models.VM {
	if uuid == "" {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v := s.vmByUUIDLocked(uuid); v != nil {
		return s.guestVMView(v, time.Now())
	}
	return nil
}

type peerReport int

const (
	peerAbsent peerReport = iota
	peerRecent
	peerUnconfirmed
)

// Inventory order can change when an agent stops reporting. Even an old
// report blocks power-on until the other definition leaves inventory.
// Resolve name-only commands and check peers under the same lock. The
// caller must send this UUID to the agent, or refuse an unresolved name.
func (s *Store) powerTarget(req models.APICommandRequest, now time.Time) (string, peerReport) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	uuid := req.VMUUID
	if uuid == "" && req.VMName != "" {
		for _, vm := range s.vms[req.HostID] {
			if vm != nil && vm.Name == req.VMName {
				if vm.UUID == "" || (uuid != "" && !strings.EqualFold(uuid, vm.UUID)) {
					return "", peerAbsent
				}
				uuid = vm.UUID
			}
		}
	}
	if uuid == "" {
		return "", peerAbsent
	}
	result := peerAbsent
	for id, vms := range s.vms {
		if id == req.HostID {
			continue
		}
		for _, vm := range vms {
			if vm != nil && strings.EqualFold(vm.UUID, uuid) {
				if h := s.hosts[id]; h == nil || now.Sub(h.LastSeen) > hostOfflineAfter {
					return uuid, peerUnconfirmed
				}
				result = peerRecent
				break
			}
		}
	}
	return uuid, result
}

// vmByUUIDLocked finds a VM, or returns nil. Two hosts can list the same VM:
// during a migration, and when it was started elsewhere after its host failed,
// because the last report of that host stays. The highest rank wins, then the
// lowest host ID. The caller holds s.mu.
func (s *Store) vmByUUIDLocked(uuid string) *models.VM {
	var found *models.VM
	var foundHost string
	best := -1
	for hostID, vms := range s.vms {
		for _, v := range vms {
			if v == nil || !strings.EqualFold(v.UUID, uuid) {
				continue
			}
			rank := s.vmRankLocked(hostID, v)
			if rank > best || rank == best && hostID < foundHost {
				found, foundHost, best = v, hostID, rank
			}
		}
	}
	return found
}

// vmRankLocked says how much a host's entry for a VM counts: a host that still
// reports comes first, then a running VM, then a paused one.
func (s *Store) vmRankLocked(hostID string, v *models.VM) int {
	rank := 0
	if h := s.hosts[hostID]; h != nil && time.Since(h.LastSeen) <= hostOfflineAfter {
		rank += 4
	}
	if v != nil && v.State == models.VMRunning {
		rank += 2
	} else if v != nil && v.State == models.VMPaused {
		rank++
	}
	return rank
}

// GetStorage returns all storage pools. Pass hostID="" for all hosts.
func (s *Store) GetStorage(hostID string) []*models.StoragePool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if hostID != "" {
		return append([]*models.StoragePool(nil), s.storage[hostID]...)
	}
	var out []*models.StoragePool
	for _, pools := range s.storage {
		out = append(out, pools...)
	}
	return out
}

// GetHostAgentAddr returns "ip:port" for routing commands. Returns "" if host unknown.
func (s *Store) GetHostAgentAddr(hostID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.hosts[hostID]
	if !ok || h.IP == "" {
		return ""
	}
	return net.JoinHostPort(h.IP, itoa(agentPort(h)))
}

func agentPort(h *models.Host) int {
	if h.AgentPort == 0 {
		return 8081
	}
	return h.AgentPort
}

// GetHostAgentPort is the port that other agents use to reach this host's agent.
func (s *Store) GetHostAgentPort(hostID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.hosts[hostID]
	if !ok {
		return ""
	}
	return itoa(agentPort(h))
}

// phantomHostPruneAfterDefault is the fallback retention when
// Features.PhantomHostPruneAfterDays isn't set (operator hasn't
// touched it, or set to 0). 30 days preserves pre-v5.57.0 behaviour.
// Tier S #13, v5.32.18.
const phantomHostPruneAfterDefault = 30 * 24 * time.Hour

// phantomHostPruneAfter resolves the operator-set retention or
// returns the default. Clamped to [1, 365] days so a typo can't
// turn into a pruner that fires every minute or never fires.
func (s *Store) phantomHostPruneAfter() time.Duration {
	d := s.features.PhantomHostPruneAfterDays
	if d <= 0 {
		return phantomHostPruneAfterDefault
	}
	if d > 365 {
		d = 365
	}
	return time.Duration(d) * 24 * time.Hour
}

// hostOfflineAfter is how long a host may be silent before it counts as offline.
const hostOfflineAfter = 2 * time.Minute

// MarkOfflineHosts sets hosts that haven't reported for >2 min to offline in memory.
//
// v5.56.0: when ExpectedDown is set, we still flip the Status to
// offline (so the host card reflects reality and placement guards
// keep rejecting the host as a destination), but we DON'T fire the
// host.offline notification — the operator already knows.
func (s *Store) MarkOfflineHosts() {
	s.mu.Lock()
	changed := false
	var nowOffline []string
	for id, h := range s.hosts {
		// After a start of the server, every host has two minutes to report.
		// GetHost and GetHosts say offline from the start.
		if time.Since(h.LastSeen) > hostOfflineAfter && time.Since(s.startedAt) > hostOfflineAfter && h.Status != models.HostOffline {
			h.Status = models.HostOffline
			changed = true
			if s.hostOnlinePrev[id] && !h.ExpectedDown {
				nowOffline = append(nowOffline, id)
			}
			s.hostOnlinePrev[id] = false
		}
	}
	s.mu.Unlock()
	if changed {
		s.hub.Publish(EventInventory, nil)
	}
	for _, id := range nowOffline {
		s.fireNotification(&models.NotificationEvent{
			Type:     NotifyHostOffline,
			Title:    "Host offline: " + id,
			Message:  id + " has not reported telemetry for >2 minutes.",
			Resource: "host/" + id,
			Severity: "critical",
			At:       time.Now().UTC(),
		})
	}
}

// hostsWithDuplicateVMsLocked protects both sides of an unresolved UUID
// conflict from automatic removal, even if both hosts have gone silent.
func (s *Store) hostsWithDuplicateVMsLocked() map[string]bool {
	first := make(map[string]string)
	keep := make(map[string]bool)
	for id, vms := range s.vms {
		for _, vm := range vms {
			if vm == nil || vm.UUID == "" {
				continue
			}
			uuid := strings.ToLower(vm.UUID)
			if other, ok := first[uuid]; ok && other != id {
				keep[id], keep[other] = true, true
			} else {
				first[uuid] = id
			}
		}
	}
	return keep
}

// PrunePhantomHosts drops hosts that have been offline beyond
// phantomHostPruneAfter(). Called from the same periodic goroutine
// that invokes MarkOfflineHosts. Fires a notification per prune so
// operators have a paper trail. Hypervisor certs tied to pruned
// hosts stay — the operator may still want to revoke them through
// the CA UI, and the cert expiry watcher keeps an eye on them.
func (s *Store) PrunePhantomHosts() {
	s.mu.Lock()
	retention := s.phantomHostPruneAfter()
	cutoff := time.Now().Add(-retention)
	var pruned []string
	var keep map[string]bool
	for id, h := range s.hosts {
		if h.LastSeen.IsZero() {
			continue
		}
		if h.LastSeen.Before(cutoff) {
			if keep == nil {
				keep = s.hostsWithDuplicateVMsLocked()
			}
			if keep[id] {
				continue
			}
			delete(s.hosts, id)
			delete(s.vms, id)
			delete(s.inventoryReceived, id)
			delete(s.storage, id)
			delete(s.hostOnlinePrev, id)
			delete(s.hostMetrics, id)
			pruned = append(pruned, id)
		}
	}
	s.mu.Unlock()
	if len(pruned) == 0 {
		return
	}
	s.hub.Publish(EventInventory, nil)
	for _, id := range pruned {
		log.Printf("phantom-prune: dropped host %s (offline > %s)", id, retention)
		auditSystem(s, "host.pruned", "host/"+id, map[string]string{
			"reason": "offline > retention",
			"cutoff": retention.String(),
		}, true, "")
	}
}
