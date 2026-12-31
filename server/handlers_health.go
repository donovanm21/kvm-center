package main

// System health endpoint (v5.33.0, P1.1). One URL that answers
// "is the deployment OK?" at a glance — admin-only, cached for 15s,
// polled by the SPA health page every 10-15s.
//
// Design principles:
//   - Every subsystem returns a { status, detail, measured_at } triple
//     so the SPA can render a uniform card without special-casing.
//   - "status" is green / amber / red. Amber = degraded but operable;
//     red = needs attention right now.
//   - No probe should trip the thing it's measuring. Cache the result
//     for healthCacheTTL so a spike of concurrent page loads doesn't
//     stampede libvirt/Mongo.
//   - Cheap reads only. Heavy work (iterating every hypervisor cert,
//     pinging every agent) happens on the cache refresh path, not the
//     request hot path.
//   - Rollup = worst-of across subsystems. Red if any red; amber if any
//     amber; otherwise green.

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"kvm-center/internal/models"
)

const (
	healthStatusGreen = "green"
	healthStatusAmber = "amber"
	healthStatusRed   = "red"

	healthCacheTTL = 15 * time.Second
)

// SystemHealth is the whole response shape. Each named subsystem
// returns a {status, headline, detail} triple; `Overall` is the
// rollup. `Aggregates` provides fleet-wide numbers + time-series
// windows the UI can render as gauges + line charts without a
// follow-up round trip. `HostBreakdown` + `Problems` feed the
// table + problems list at the bottom of the dashboard.
type SystemHealth struct {
	Overall       string            `json:"overall"` // green | amber | red
	GeneratedAt   time.Time         `json:"generated_at"`
	ControlPlane  SubsystemHealth   `json:"control_plane"`
	Database      SubsystemHealth   `json:"database"`
	TLS           SubsystemHealth   `json:"tls"`
	Hypervisors   SubsystemHealth   `json:"hypervisors"`
	GuestTools    SubsystemHealth   `json:"guest_tools"`
	Migrations    SubsystemHealth   `json:"migrations"`
	Snapshots     SubsystemHealth   `json:"snapshots"`
	CommandLog    SubsystemHealth   `json:"command_log"`
	Aggregates    HealthAggregates  `json:"aggregates"`
	HostBreakdown []HostHealthBrief `json:"host_breakdown"`
	Problems      []HealthProblem   `json:"problems"`
}

// HealthAggregates carries fleet-wide numbers + recent time-series so
// the UI can render gauges + 1h line charts without follow-up calls.
type HealthAggregates struct {
	FleetCPUPct     float64         `json:"fleet_cpu_pct"`      // current weighted avg
	FleetMemPct     float64         `json:"fleet_mem_pct"`      // current weighted avg
	FleetVMCount    int             `json:"fleet_vm_count"`     // total VMs across hosts
	FleetVMRunning  int             `json:"fleet_vm_running"`   // running only
	FleetCPUCores   int             `json:"fleet_cpu_cores"`    // sum of host CPUCount
	FleetMemTotalGB float64         `json:"fleet_mem_total_gb"` // sum of host MemTotalMB
	MigrationsToday int             `json:"migrations_today"`   // count of records started in last 24h
	SnapshotBlocked int             `json:"snapshot_blocked"`   // VMs with SnapshotsBlockedReason set
	Series          AggregateSeries `json:"series"`
}

// AggregateSeries is a thin DTO of parallel arrays — easy to iterate
// in the SPA, and trivially JSON-serialisable. Timestamps in unix
// seconds UTC. Sampled from the per-host metric ring buffers; each
// tick is the fleet-weighted average at that instant.
type AggregateSeries struct {
	T      []int64   `json:"t"`       // unix seconds
	CPUPct []float64 `json:"cpu_pct"` // 0–100
	MemPct []float64 `json:"mem_pct"` // 0–100
	VMs    []int     `json:"vms"`     // running VM count across fleet
}

// HostHealthBrief is one row in the host breakdown list. Keep fields
// narrow so the whole response stays small even on a large fleet.
type HostHealthBrief struct {
	ID            string  `json:"id"`
	Status        string  `json:"status"` // online | offline
	AgentVersion  string  `json:"agent_version,omitempty"`
	AgentRevision string  `json:"agent_revision,omitempty"`
	CPUPct        float64 `json:"cpu_pct"`
	MemPct        float64 `json:"mem_pct"`
	VMCount       int     `json:"vm_count"`
	StoragePct    float64 `json:"storage_pct"`
	LastSeen      int64   `json:"last_seen"` // unix seconds
	Outdated      bool    `json:"outdated,omitempty"`
	Maintenance   bool    `json:"maintenance,omitempty"`
}

// HealthProblem is one aggregated issue surfaced on the dashboard —
// offline hosts, stranded commands, soon-to-expire certs, stuck
// migrations. Kept separate from audit events: problems are the
// **current** state, not history.
type HealthProblem struct {
	Severity string `json:"severity"` // amber | red (green items aren't problems)
	Source   string `json:"source"`   // "database" | "backup" | "hypervisors" | "tls" | "migrations" | "command_log" | "snapshots"
	Resource string `json:"resource"`
	Summary  string `json:"summary"`
}

type SubsystemHealth struct {
	Status     string            `json:"status"` // green | amber | red
	Headline   string            `json:"headline"`
	Detail     map[string]string `json:"detail,omitempty"`
	MeasuredAt time.Time         `json:"measured_at"`
}

// healthCache holds the last computed SystemHealth so concurrent
// operator page loads share one snapshot. Refreshed lazily in a
// singleflight fashion: the first request past healthCacheTTL does
// the work, others wait on cacheMu.
var healthCache struct {
	mu         sync.Mutex
	value      *SystemHealth
	computedAt time.Time
}

func handleSystemHealth(store *Store, ca *ClusterCA, reloader *CertReloader, signer *GrantSigner) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		h := getCachedSystemHealth(store, ca, reloader, signer)
		writeJSON(w, http.StatusOK, h)
	}
}

func getCachedSystemHealth(store *Store, ca *ClusterCA, reloader *CertReloader, signer *GrantSigner) *SystemHealth {
	healthCache.mu.Lock()
	defer healthCache.mu.Unlock()
	if healthCache.value != nil && time.Since(healthCache.computedAt) < healthCacheTTL {
		return healthCache.value
	}
	h := computeSystemHealth(store, ca, reloader, signer)
	healthCache.value = h
	healthCache.computedAt = time.Now()
	return h
}

func computeSystemHealth(store *Store, ca *ClusterCA, reloader *CertReloader, signer *GrantSigner) *SystemHealth {
	now := time.Now().UTC()
	h := &SystemHealth{GeneratedAt: now}
	h.ControlPlane = checkControlPlane()
	h.Database = checkDatabase(store)
	h.TLS = checkTLS(ca, reloader, signer)
	h.Hypervisors = checkHypervisors(store)
	h.GuestTools = checkGuestTools(store)
	h.Migrations = checkMigrations(store)
	h.Snapshots = checkSnapshots(store)
	h.CommandLog = checkCommandLog(store)
	h.Aggregates = computeAggregates(store)
	h.HostBreakdown = computeHostBreakdown(store)
	h.Problems = computeProblems(store, ca, reloader)
	states := []SubsystemHealth{
		h.ControlPlane, h.Database, h.TLS, h.Hypervisors,
		h.GuestTools, h.Migrations, h.Snapshots, h.CommandLog,
	}
	// Some problems belong to none of these, such as a failed backup.
	for _, p := range h.Problems {
		states = append(states, SubsystemHealth{Status: p.Severity})
	}
	h.Overall = rollup(states...)
	return h
}

// computeAggregates sums fleet-wide capacity + builds a 1h aggregate
// time-series by averaging per-host ring samples at each timestamp.
// Approximation: we line up each host's samples chronologically and
// compute a weighted average using hostMetricCap slots. Not pixel-
// perfect if hosts don't share the same 30s tick phase, but close
// enough for a dashboard.
func computeAggregates(store *Store) HealthAggregates {
	var agg HealthAggregates
	hosts := store.GetHosts()
	var cpuWeighted, memWeighted, weight float64
	for _, h := range hosts {
		if h == nil {
			continue
		}
		agg.FleetCPUCores += h.CPUCount
		agg.FleetMemTotalGB += float64(h.MemTotalMB) / 1024
		if h.Status == models.HostOnline {
			w := float64(h.CPUCount)
			if w == 0 {
				w = 1
			}
			cpuWeighted += h.CPUUsage * w
			memWeighted += h.MemUsage * w
			weight += w
		}
	}
	if weight > 0 {
		agg.FleetCPUPct = cpuWeighted / weight
		agg.FleetMemPct = memWeighted / weight
	}
	// VM count + running count across fleet.
	for _, hostID := range listHostIDs(store) {
		for _, v := range store.GetVMs(hostID) {
			if v == nil {
				continue
			}
			agg.FleetVMCount++
			if v.State == models.VMRunning {
				agg.FleetVMRunning++
			}
		}
	}
	// Snapshot-blocked count.
	for _, hostID := range listHostIDs(store) {
		for _, v := range store.GetVMs(hostID) {
			if v != nil && v.SnapshotsBlockedReason != "" {
				agg.SnapshotBlocked++
			}
		}
	}
	// Migrations started in the last 24h.
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	for _, m := range store.GetMigrations() {
		if m != nil && m.StartedAt >= cutoff {
			agg.MigrationsToday++
		}
	}
	agg.Series = aggregateSeriesFromHosts(store)
	return agg
}

// The chart of the fleet covers the last hour in steps of 30 seconds. A host
// counts at a step when it had reported within hostOfflineAfter before it.
const (
	aggregateWindow = time.Hour
	aggregateStep   = 30 * time.Second
)

// aggregateSeriesFromHosts combines the hosts' metric rings by time, because a
// new host has fewer samples than the others and an offline one has old ones.
// CPU and memory are weighted by the hosts' CPUs, as the current values are.
func aggregateSeriesFromHosts(store *Store) AggregateSeries {
	type hostSeries struct {
		samples []hostMetricSample
		weight  float64
		next    int
	}
	var all []*hostSeries
	var first, last time.Time
	for _, h := range store.GetHosts() {
		if h == nil {
			continue
		}
		s := store.HostMetricsSnapshot(h.ID)
		if len(s) == 0 {
			continue
		}
		all = append(all, &hostSeries{samples: s, weight: float64(max(1, h.CPUCount))})
		if first.IsZero() || s[0].T.Before(first) {
			first = s[0].T
		}
		if end := s[len(s)-1].T; end.After(last) {
			last = end
		}
	}
	out := AggregateSeries{T: []int64{}, CPUPct: []float64{}, MemPct: []float64{}, VMs: []int{}}
	if len(all) == 0 {
		return out
	}
	steps := int(min(last.Sub(first), aggregateWindow) / aggregateStep)
	for i := steps; i >= 0; i-- {
		at := last.Add(-time.Duration(i) * aggregateStep)
		var cpu, mem, weight float64
		vms := 0
		for _, h := range all {
			for h.next < len(h.samples) && !h.samples[h.next].T.After(at) {
				h.next++
			}
			if h.next == 0 || at.Sub(h.samples[h.next-1].T) > hostOfflineAfter {
				continue
			}
			s := h.samples[h.next-1]
			cpu += s.CPU * h.weight
			mem += s.Mem * h.weight
			weight += h.weight
			vms += s.Running
		}
		if weight == 0 {
			continue
		}
		out.T = append(out.T, at.Unix())
		out.CPUPct = append(out.CPUPct, cpu/weight)
		out.MemPct = append(out.MemPct, mem/weight)
		out.VMs = append(out.VMs, vms)
	}
	return out
}

func listHostIDs(store *Store) []string {
	hosts := store.GetHosts()
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if h != nil {
			out = append(out, h.ID)
		}
	}
	return out
}

// computeHostBreakdown is the per-row data for the dashboard's host
// table. Derived fields mirror the per-host card on the Hosts page
// so the operator has one consistent shape to read.
func computeHostBreakdown(store *Store) []HostHealthBrief {
	hosts := store.GetHosts()
	out := make([]HostHealthBrief, 0, len(hosts))
	for _, h := range hosts {
		if h == nil {
			continue
		}
		pools := store.GetStorage(h.ID)
		var cap, alloc float64
		for _, p := range pools {
			if p == nil {
				continue
			}
			cap += p.CapacityGB
			alloc += p.AllocationGB
		}
		var storagePct float64
		if cap > 0 {
			storagePct = (alloc / cap) * 100
		}
		out = append(out, HostHealthBrief{
			ID:            h.ID,
			Status:        string(h.Status),
			AgentVersion:  h.AgentVersion,
			AgentRevision: h.AgentRevision,
			CPUPct:        h.CPUUsage,
			MemPct:        h.MemUsage,
			VMCount:       h.VMCount,
			StoragePct:    storagePct,
			LastSeen:      h.LastSeen.Unix(),
			Outdated:      h.AgentVersion != "" && h.AgentVersion != Version,
			Maintenance:   h.MaintenanceMode,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// computeProblems aggregates the "needs attention right now" items
// into a flat list for the dashboard's bottom panel. Duplicates what
// the subsystem cards show but concentrated — the operator should be
// able to skim one table and triage.
func computeProblems(store *Store, ca *ClusterCA, reloader *CertReloader) []HealthProblem {
	probs := []HealthProblem{}
	nowT := time.Now()

	// Reports that arrive and are refused. The host looks offline and is not.
	refused := store.recentRefusals(nowT)
	for id, reason := range refused {
		probs = append(probs, HealthProblem{
			Severity: "red",
			Source:   "hypervisors",
			Resource: "host/" + id,
			Summary:  "The host reports, but its reports are refused: " + reason,
		})
	}
	sort.Slice(probs, func(i, j int) bool { return probs[i].Resource < probs[j].Resource })

	if f := store.saveFailing.Load(); f != nil {
		probs = append(probs, HealthProblem{
			Severity: "red",
			Source:   "database",
			Resource: "database",
			Summary:  "Changes are not being saved since " + f.since.Format(time.RFC3339) + " and are lost at the next restart: " + f.err.Error(),
		})
	}

	if sc := store.GetBackupSchedule(); sc != nil && sc.Enabled && sc.LastRunErr != "" {
		probs = append(probs, HealthProblem{
			Severity: "red",
			Source:   "backup",
			Resource: "backup",
			Summary:  "The scheduled backup failed at " + sc.LastRunAt.UTC().Format(time.RFC3339) + ": " + sc.LastRunErr,
		})
	}

	// Offline hypervisors.
	for _, h := range store.GetHosts() {
		if h == nil || refused[h.ID] != "" {
			continue
		}
		if h.Status != models.HostOnline {
			probs = append(probs, HealthProblem{
				Severity: "red",
				Source:   "hypervisors",
				Resource: "host/" + h.ID,
				Summary:  "Host offline since " + h.LastSeen.UTC().Format(time.RFC3339),
			})
		}
	}
	for id, reason := range store.hostsWithoutLibvirt() {
		probs = append(probs, HealthProblem{
			Severity: "red",
			Source:   "hypervisors",
			Resource: "host/" + id,
			Summary:  "libvirt does not answer; VMs and storage pools are shown as last known (" + reason + ")",
		})
	}
	// Outdated hypervisor agents (amber).
	for _, h := range store.GetHosts() {
		if h == nil || h.AgentVersion == "" || h.AgentVersion == Version {
			continue
		}
		if h.Status != models.HostOnline {
			continue // already flagged as offline
		}
		probs = append(probs, HealthProblem{
			Severity: "amber",
			Source:   "hypervisors",
			Resource: "host/" + h.ID,
			Summary:  "Agent on " + h.AgentVersion + "; control plane is " + Version,
		})
	}
	// Expiring certs.
	if reloader != nil {
		if c, err := reloader.CurrentCert(); err == nil {
			days := daysUntil(c.NotAfter, nowT)
			if days < leafCriticalDays {
				probs = append(probs, HealthProblem{
					Severity: "red",
					Source:   "tls",
					Resource: "server-cert",
					Summary:  "Server TLS cert " + expiry(c.NotAfter, nowT),
				})
			} else if days < leafWarnDays {
				probs = append(probs, HealthProblem{
					Severity: "amber",
					Source:   "tls",
					Resource: "server-cert",
					Summary:  "Server TLS cert " + expiry(c.NotAfter, nowT),
				})
			}
		}
	}
	if ca != nil {
		if cert := ca.Cert(); cert != nil {
			days := daysUntil(cert.NotAfter, nowT)
			if days < caCriticalDays {
				probs = append(probs, HealthProblem{
					Severity: "red",
					Source:   "tls",
					Resource: "cluster-ca",
					Summary:  "Cluster CA " + expiry(cert.NotAfter, nowT),
				})
			} else if days < caWarnDays {
				probs = append(probs, HealthProblem{
					Severity: "amber",
					Source:   "tls",
					Resource: "cluster-ca",
					Summary:  "Cluster CA " + expiry(cert.NotAfter, nowT),
				})
			}
		}
	}
	// Agents reporting without their enrolment certificate.
	for _, h := range store.GetHosts() {
		if h == nil || h.Status != models.HostOnline || !store.telemetryUncertified(h.ID) {
			continue
		}
		probs = append(probs, HealthProblem{
			Severity: "amber",
			Source:   "hypervisors",
			Resource: "host/" + h.ID,
			Summary:  "Agent reports without a valid enrolment certificate; upgrade the agent, or re-enrol the host",
		})
	}
	if store.migrationCA != nil {
		probs = append(probs, store.streamTLSProblems()...)
	}
	// Enrolment certificates that run out. Nothing renews them by itself.
	for _, c := range store.listHypervisorCerts() {
		days := daysUntil(c.NotAfter, nowT)
		if !c.RevokedAt.IsZero() || days >= leafWarnDays || store.GetHost(c.HostID) == nil {
			continue
		}
		p := HealthProblem{Severity: "amber", Source: "hypervisors", Resource: "host/" + c.HostID,
			Summary: "Enrolment certificate " + expiry(c.NotAfter, nowT) + "; enrol the host again before then"}
		if days < leafCriticalDays {
			p.Severity = "red"
		}
		if !nowT.Before(c.NotAfter) {
			p.Summary = "Enrolment certificate has expired; enrol the host again"
		}
		probs = append(probs, p)
	}
	for _, m := range store.GetMigrations() {
		if m != nil && store.migrationStuck(m, nowT) {
			probs = append(probs, HealthProblem{
				Severity: "red",
				Source:   "migrations",
				Resource: "migration/" + m.ID,
				Summary: "Running " + strings.TrimSuffix(nowT.Sub(time.Unix(m.StartedAt, 0)).Round(time.Minute).String(), "0s") +
					", and its source host does not report; check on which host the VM is",
			})
		}
	}
	// Stranded command log entries.
	if store.commandLog != nil {
		for _, e := range store.commandLog.List(0) {
			if e.Outcome == "unknown" {
				probs = append(probs, HealthProblem{
					Severity: "amber",
					Source:   "command_log",
					Resource: "request/" + e.RequestID,
					Summary:  e.Action + " on " + e.VMName + " stranded; awaiting operator resolution",
				})
			}
		}
	}
	// Snapshot-blocked VMs.
	for _, hostID := range listHostIDs(store) {
		for _, v := range store.GetVMs(hostID) {
			if v != nil && v.SnapshotsBlockedReason != "" {
				probs = append(probs, HealthProblem{
					Severity: "amber",
					Source:   "snapshots",
					Resource: "vm/" + v.UUID,
					Summary:  v.Name + ": snapshots blocked (" + v.SnapshotsBlockedReason + ")",
				})
			}
		}
	}
	return probs
}

func rollup(subs ...SubsystemHealth) string {
	worst := healthStatusGreen
	for _, s := range subs {
		if s.Status == healthStatusRed {
			return healthStatusRed
		}
		if s.Status == healthStatusAmber {
			worst = healthStatusAmber
		}
	}
	return worst
}

// checkControlPlane: version + uptime + goroutine count. Amber when
// the goroutine count spikes past a loose sanity cap (something's
// probably leaking) — not red, because a temporary spike during a
// migration storm is normal.
func checkControlPlane() SubsystemHealth {
	now := time.Now().UTC()
	uptime := time.Since(serverStartedAt).Round(time.Second)
	goroutines := runtime.NumGoroutine()
	detail := map[string]string{
		"version":    Version,
		"git_sha":    GitSHA,
		"go_version": runtime.Version(),
		"uptime":     uptime.String(),
		"goroutines": fmt.Sprintf("%d", goroutines),
	}
	status := healthStatusGreen
	headline := "Running " + Version + " for " + uptime.String()
	// 2000 is a wide cap — typical steady-state is under 200.
	if goroutines > 2000 {
		status = healthStatusAmber
		headline = fmt.Sprintf("Goroutine count high: %d", goroutines)
	}
	return SubsystemHealth{Status: status, Headline: headline, Detail: detail, MeasuredAt: now}
}

// checkDatabase: ping the backend via its Info(ctx) call, which
// already ships a Healthy flag + endpoint + size.
func checkDatabase(store *Store) SubsystemHealth {
	now := time.Now().UTC()
	if store.backend == nil {
		return SubsystemHealth{Status: healthStatusAmber, Headline: "No backend configured", MeasuredAt: now}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	info := store.backend.Info(ctx)
	detail := map[string]string{
		"type":     info.Type,
		"endpoint": info.Endpoint,
	}
	if info.SizeBytes > 0 {
		detail["size_bytes"] = fmt.Sprintf("%d", info.SizeBytes)
	}
	if info.LastModified != "" {
		detail["last_modified"] = info.LastModified
	}
	if !info.Healthy {
		return SubsystemHealth{
			Status:     healthStatusRed,
			Headline:   "Backend unhealthy: " + info.Error,
			Detail:     detail,
			MeasuredAt: now,
		}
	}
	// Not red: /health would answer 503, and the restart that follows loses
	// what could not be saved. computeProblems lists it in red.
	if f := store.saveFailing.Load(); f != nil {
		return SubsystemHealth{
			Status:     healthStatusAmber,
			Headline:   "Changes are not being saved: " + f.err.Error(),
			Detail:     detail,
			MeasuredAt: now,
		}
	}
	return SubsystemHealth{
		Status:     healthStatusGreen,
		Headline:   info.Type + " reachable",
		Detail:     detail,
		MeasuredAt: now,
	}
}

// checkTLS: server cert + cluster CA + grant signer. Reuses the
// expiry thresholds from cert_watcher.go.
func checkTLS(ca *ClusterCA, reloader *CertReloader, signer *GrantSigner) SubsystemHealth {
	now := time.Now().UTC()
	detail := map[string]string{}
	worst := healthStatusGreen
	headline := "All certificates healthy"
	nowT := time.Now()
	if reloader != nil {
		if c, err := reloader.CurrentCert(); err == nil {
			days := daysUntil(c.NotAfter, nowT)
			detail["server_cert_days"] = fmt.Sprintf("%d", days)
			detail["server_cert_not_after"] = c.NotAfter.UTC().Format(time.RFC3339)
			if days < leafCriticalDays {
				worst = healthStatusRed
				headline = "Server cert " + expiry(c.NotAfter, nowT)
			} else if days < leafWarnDays && worst == healthStatusGreen {
				worst = healthStatusAmber
				headline = "Server cert " + expiry(c.NotAfter, nowT)
			}
		}
	}
	if ca != nil {
		if cert := ca.Cert(); cert != nil {
			days := daysUntil(cert.NotAfter, nowT)
			detail["ca_days"] = fmt.Sprintf("%d", days)
			detail["ca_not_after"] = cert.NotAfter.UTC().Format(time.RFC3339)
			if days < caCriticalDays && worst != healthStatusRed {
				worst = healthStatusRed
				headline = "Cluster CA " + expiry(cert.NotAfter, nowT)
			} else if days < caWarnDays && worst == healthStatusGreen {
				worst = healthStatusAmber
				headline = "Cluster CA " + expiry(cert.NotAfter, nowT)
			}
		}
	}
	if signer != nil {
		_, prev, rotAt, grace := signer.RotationState()
		if prev != "" {
			detail["grant_signer_rotating"] = "true"
			detail["grant_rotated_at"] = rotAt.Format(time.RFC3339)
			detail["grant_grace_expires_at"] = grace.Format(time.RFC3339)
		}
	}
	return SubsystemHealth{Status: worst, Headline: headline, Detail: detail, MeasuredAt: now}
}

// checkHypervisors: count online / offline / version-drifted agents.
// Red if any hypervisor has gone offline within the normal
// telemetry window; amber if any agent is on a non-current version.
func checkHypervisors(store *Store) SubsystemHealth {
	now := time.Now().UTC()
	hosts := store.GetHosts()
	total, online, offline, outdated := 0, 0, 0, 0
	withoutLibvirt := len(store.hostsWithoutLibvirt())
	outdatedList := []string{}
	for _, h := range hosts {
		if h == nil {
			continue
		}
		total++
		if h.Status != models.HostOnline {
			offline++
		} else {
			online++
		}
		if h.AgentVersion != "" && h.AgentVersion != Version {
			outdated++
			outdatedList = append(outdatedList, h.ID+"="+h.AgentVersion)
		}
	}
	detail := map[string]string{
		"total":   fmt.Sprintf("%d", total),
		"online":  fmt.Sprintf("%d", online),
		"offline": fmt.Sprintf("%d", offline),
	}
	if len(outdatedList) > 0 {
		sort.Strings(outdatedList)
		detail["outdated_agents"] = fmt.Sprintf("%d", outdated)
		detail["outdated_list"] = fmt.Sprintf("%v", outdatedList)
	}
	if total == 0 {
		return SubsystemHealth{Status: healthStatusAmber, Headline: "No hypervisors enrolled", Detail: detail, MeasuredAt: now}
	}
	switch {
	case offline > 0:
		return SubsystemHealth{Status: healthStatusRed, Headline: fmt.Sprintf("%d of %d hypervisors offline", offline, total), Detail: detail, MeasuredAt: now}
	case withoutLibvirt > 0:
		return SubsystemHealth{Status: healthStatusRed, Headline: fmt.Sprintf("libvirt does not answer on %d of %d hypervisors", withoutLibvirt, total), Detail: detail, MeasuredAt: now}
	case outdated > 0:
		return SubsystemHealth{Status: healthStatusAmber, Headline: fmt.Sprintf("%d hypervisor agent(s) on outdated version", outdated), Detail: detail, MeasuredAt: now}
	default:
		return SubsystemHealth{Status: healthStatusGreen, Headline: fmt.Sprintf("%d of %d hypervisors online", online, total), Detail: detail, MeasuredAt: now}
	}
}

// checkGuestTools counts the guests that report, and those of them with other
// kvm-tools than the server's. The last report of a guest stays in the store
// when its VM is stopped or deleted, so old ones are left out.
func checkGuestTools(store *Store) SubsystemHealth {
	now := time.Now().UTC()
	total, versions := 0, map[string]int{}
	store.mu.RLock()
	for _, g := range store.guestData {
		if !guestReportFresh(g, now) {
			continue
		}
		total++
		versions[g.Payload.KVMToolsVersion]++
	}
	store.mu.RUnlock()

	outdated := 0
	for v, c := range versions {
		if v != Version && v != "" {
			outdated += c
		}
	}
	detail := map[string]string{
		"total":    fmt.Sprintf("%d", total),
		"outdated": fmt.Sprintf("%d", outdated),
	}
	for v, c := range versions {
		if v == "" {
			continue
		}
		detail["version_"+v] = fmt.Sprintf("%d", c)
	}
	status := healthStatusGreen
	headline := fmt.Sprintf("%d guests reporting", total)
	if outdated > 0 {
		status = healthStatusAmber
		headline = fmt.Sprintf("%d of %d guests on outdated kvm-tools", outdated, total)
	}
	return SubsystemHealth{Status: status, Headline: headline, Detail: detail, MeasuredAt: now}
}

// migrationStuck reports whether nothing is known about a migration that takes
// long. A copy may take many hours; while the agent of its source reports, the
// server follows it to its end.
func (s *Store) migrationStuck(m *models.MigrationRecord, now time.Time) bool {
	if m.Status != "running" || now.Sub(time.Unix(m.StartedAt, 0)) <= strandedTimeout {
		return false
	}
	source := s.GetHost(m.SourceHost)
	return source == nil || source.Status != models.HostOnline
}

// expiry says when a certificate runs out, or that it has.
func expiry(notAfter, now time.Time) string {
	if !now.Before(notAfter) {
		return "has expired"
	}
	return fmt.Sprintf("expires in %d days", daysUntil(notAfter, now))
}

// checkMigrations: active count + those that nothing is known about.
func checkMigrations(store *Store) SubsystemHealth {
	nowT := time.Now()
	now := nowT.UTC()
	active, stuck := 0, 0
	for _, m := range store.GetMigrations() {
		if m == nil || m.Status != "running" {
			continue
		}
		active++
		if store.migrationStuck(m, nowT) {
			stuck++
		}
	}
	detail := map[string]string{
		"active": fmt.Sprintf("%d", active),
		"stuck":  fmt.Sprintf("%d", stuck),
	}
	switch {
	case stuck > 0:
		return SubsystemHealth{Status: healthStatusRed, Headline: fmt.Sprintf("%d migration(s) without news from the source host", stuck), Detail: detail, MeasuredAt: now}
	case active > 0:
		return SubsystemHealth{Status: healthStatusGreen, Headline: fmt.Sprintf("%d migration(s) in flight", active), Detail: detail, MeasuredAt: now}
	default:
		return SubsystemHealth{Status: healthStatusGreen, Headline: "No active migrations", Detail: detail, MeasuredAt: now}
	}
}

// checkSnapshots: count VMs blocked from taking snapshots + any
// recent policy-run failures.
func checkSnapshots(store *Store) SubsystemHealth {
	now := time.Now().UTC()
	blocked := 0
	for _, v := range store.GetVMs("") {
		if v != nil && v.SnapshotsBlockedReason != "" {
			blocked++
		}
	}
	detail := map[string]string{
		"snapshot_blocked_vms": fmt.Sprintf("%d", blocked),
	}
	status := healthStatusGreen
	headline := "All VMs snapshot-capable"
	if blocked > 0 {
		status = healthStatusAmber
		headline = fmt.Sprintf("%d VM(s) have snapshots blocked (UEFI pflash)", blocked)
	}
	return SubsystemHealth{Status: status, Headline: headline, Detail: detail, MeasuredAt: now}
}

// checkCommandLog: count entries in "unknown" outcome (stranded by
// a restart and not yet resolved by the operator).
func checkCommandLog(store *Store) SubsystemHealth {
	now := time.Now().UTC()
	if store.commandLog == nil {
		return SubsystemHealth{Status: healthStatusGreen, Headline: "Command log disabled", MeasuredAt: now}
	}
	unknown := 0
	for _, e := range store.commandLog.List(0) {
		if e.Outcome == "unknown" {
			unknown++
		}
	}
	detail := map[string]string{
		"unknown_outcome": fmt.Sprintf("%d", unknown),
	}
	status := healthStatusGreen
	headline := "No stranded commands"
	if unknown > 0 {
		status = healthStatusAmber
		headline = fmt.Sprintf("%d command(s) stranded as 'unknown' awaiting operator review", unknown)
	}
	return SubsystemHealth{Status: status, Headline: headline, Detail: detail, MeasuredAt: now}
}
