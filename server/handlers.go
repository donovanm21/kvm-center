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
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"kvm-center/internal/affinitypolicy"
	"kvm-center/internal/agentauth"
	"kvm-center/internal/models"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("handlers: encode error: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// POST /api/telemetry — agents call this every N seconds.
func handleTelemetry(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}

		var payload models.TelemetryPayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}

		// Always derive agent IP from the connection — the payload's
		// self-reported IP is unauthenticated and could be spoofed to
		// poison inventory entries.
		payload.IP = clientIP(r)
		// The same goes for the time: whether a host is online is a matter of
		// when the report arrived. By a clock that is behind, a working host
		// would be offline; by one that is ahead, a dead host would be online.
		payload.Timestamp = time.Now()
		if payload.AgentPort == 0 {
			payload.AgentPort = 8081
		}

		// v5.54.0 — reject telemetry from a retired host_id. Without
		// this, ApplyTelemetry would silently re-create the host row
		// every 15 s, undoing the operator's Delete click. Status 410
		// (Gone) is the right shape; agents that get this should stop
		// telemetering. The retire flow already SHOULD have fired
		// RETIRE at the agent — this is the belt-and-braces guard for
		// agents that were unreachable at retire time.
		if store.IsHostRemoved(payload.HostID) {
			writeError(w, http.StatusGone, "host has been retired from this kvm-center; uninstall the agent or unretire to re-enrol")
			return
		}

		certified, err := store.admitTelemetry(&payload, store.certifiedAgentHost(r))
		if err != nil {
			if shouldLogTelemetry("refused|" + payload.IP) {
				log.Printf("telemetry: refused report for host=%q from %s: %v", payload.HostID, payload.IP, err)
			}
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		err = store.ApplyTelemetry(&payload)
		store.noteReport(payload.HostID, err)
		if err != nil {
			if shouldLogTelemetry("refused|" + payload.HostID) {
				log.Printf("telemetry: refused report for host=%q from %s: %v", payload.HostID, payload.IP, err)
			}
			// The reason can name another host. It is for the operator.
			writeError(w, http.StatusConflict, "report refused; System Health on the server says why")
			return
		}
		// Log once every 5 minutes per host instead of every tick, so
		// large fleets don't drown the log shipper. The audit log
		// captures the per-tick state machine; this log line is just
		// for human-eyeballing.
		if shouldLogTelemetry(payload.HostID) {
			log.Printf("telemetry: %s  host=%s  vms=%d  cpu=%.1f%%  mem=%.1f%%",
				payload.IP, payload.HostID, len(payload.VMs), payload.CPUUsage, payload.MemUsage)
		}

		reply := map[string]any{
			"status": "ok",
			// command_auth signals that this server signs its command
			// requests (C1, internal/agentauth). Agents begin enforcing
			// signatures only once they see this true, so an old/unsigning
			// server can't lock the fleet out. Honors the kill-switch.
			// Sent to uncertified agents too: they read a missing field as
			// false and would go back to accepting unsigned commands.
			"command_auth":         !commandAuthDisabled(),
			"command_auth_version": agentauth.Version,
		}
		if certified {
			// The key that signs commands and console tokens. Ships on
			// every certified reply so a rotation propagates within one
			// telemetry tick.
			secret := store.GetOrCreateConsoleSecret()
			reply["console_secret"] = secret
			// Just after a rotation the server still signs with the outgoing
			// secret. An agent that started since then does not know it.
			if signing := store.agentSigningSecret(); signing != secret {
				reply["console_secret_prev"] = signing
			}
			store.addMigrationTLS(reply, &payload)
		}
		writeJSON(w, http.StatusOK, reply)
	}
}

// GET /api/hosts — list all known hypervisors.
func handleGetHosts(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		writeJSON(w, http.StatusOK, store.GetHosts())
	}
}

// GET /api/hosts/{id} — single host detail.
func handleGetHost(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/hosts/")
		h := store.GetHost(id)
		if h == nil {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		writeJSON(w, http.StatusOK, h)
	}
}

// DELETE /api/hosts/{id} — remove a hypervisor from the inventory
// (and its VM + storage rows + enrolment cert). Physical VMs on the
// host are not affected. Blocked when a migration is in-flight that
// references the host as source or destination. `host.manage` gated
// at route registration time.
func handleDeleteHost(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			writeError(w, http.StatusMethodNotAllowed, "DELETE only")
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/hosts/")
		h := store.GetHost(id)
		if h == nil {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		// Safety: refuse while a migration references this host.
		for _, m := range store.GetMigrations() {
			if m == nil || m.Status != "running" {
				continue
			}
			if strings.EqualFold(m.SourceHost, id) || strings.EqualFold(m.DestHost, id) {
				writeError(w, http.StatusConflict,
					"refusing to delete — migration "+m.ID+" is in flight against this host; cancel it first")
				return
			}
		}
		vmCount := len(store.GetVMs(id))
		poolCount := len(store.GetStorage(id))

		// v5.54.0 retire flow:
		//   1. fire RETIRE at the agent so it stops + cleans up files
		//   2. add host_id to the deny-list so a straggling agent
		//      can't recreate the row via /api/telemetry
		//   3. then DeleteHost as before
		// Query string ?keep_files=1 leaves /opt/kvm-center, certs, and
		// libvirt drop-ins alone (only stops the systemd unit). Default
		// is full uninstall — matches what an operator clicking Delete
		// usually wants.
		keepFiles := r.URL.Query().Get("keep_files") == "1"
		reason := strings.TrimSpace(r.URL.Query().Get("reason"))
		if err := store.revokeCertsOfHost(id); err != nil {
			log.Printf("retire: %s: %v", id, err)
			writeError(w, http.StatusInternalServerError, "cannot publish the revocation of the host's certificate: "+err.Error())
			return
		}
		agentRetireErr := sendAgentRetire(store, h, !keepFiles)
		if agentRetireErr != nil {
			log.Printf("retire: agent unreachable for %s — proceeding with deny-list anyway: %v", id, agentRetireErr)
		}

		actor := ""
		if u := userFromRequest(r); u != nil {
			actor = u.ID
		}
		store.MarkHostRemoved(id, actor, reason)
		store.DeleteHost(id)

		auditDetail := map[string]string{
			"vm_rows":      strconv.Itoa(vmCount),
			"storage_rows": strconv.Itoa(poolCount),
			"reason":       reason,
			"keep_files":   boolToStr(keepFiles),
		}
		if agentRetireErr != nil {
			auditDetail["agent_retire_error"] = agentRetireErr.Error()
		}
		audit(store, r, AuditHostDelete, "host/"+id, auditDetail, true, "")
		// v5.60.10 — also surface in Recent Tasks. Host retire is a
		// high-visibility operator action; pre-fix it only landed in
		// the audit log, which surprised operators expecting the pane
		// to show "what I just did". See feedback_recent_tasks_scope.md.
		recordOperatorTask(store, r, AuditHostDelete, "host/"+id, auditDetail, true, "")
		writeJSON(w, http.StatusOK, map[string]any{
			"deleted":            id,
			"vm_rows":            vmCount,
			"storage_rows":       poolCount,
			"agent_retired":      agentRetireErr == nil,
			"agent_retire_error": agentRetireErrToStr(agentRetireErr),
		})
	}
}

// GET /api/vms[?host=<id>&search=<q>] — list VMs, optionally filtered.
func handleGetVMs(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		hostID := r.URL.Query().Get("host")
		search := strings.ToLower(r.URL.Query().Get("search"))

		vms := store.GetVMs(hostID)
		if search != "" {
			var filtered []*models.VM
			for _, v := range vms {
				if strings.Contains(strings.ToLower(v.Name), search) ||
					strings.Contains(strings.ToLower(v.UUID), search) ||
					strings.Contains(strings.ToLower(v.HostID), search) ||
					strings.Contains(strings.Join(store.GetVMTags(v.UUID), " "), search) {
					filtered = append(filtered, v)
				}
			}
			vms = filtered
		}
		if vms == nil {
			vms = []*models.VM{}
		}
		out := make([]vmTagView, 0, len(vms))
		for _, vm := range vms {
			if vm != nil {
				out = append(out, tagView(store, vm))
			}
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// GET /api/vms/{uuid} — single VM by UUID (v5.33.7). Introduced so
// the Claude skill and any other client can fetch a VM without the
// overhead of pulling + filtering /api/vms. Case-insensitive UUID
// compare; 404 when the UUID isn't in any host's current inventory.
func handleGetVMByUUID(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/vms/")
		// Reject anything that still has a slash in it — the explicit
		// subpath handlers (snapshots/screenshot/…) should have matched
		// those. A slash-bearing remainder here means the caller asked
		// for an endpoint we don't implement yet.
		if rest == "" || strings.Contains(rest, "/") {
			writeError(w, http.StatusNotFound, "unknown VM sub-resource")
			return
		}
		vm := store.GetVMByUUID(rest)
		if vm == nil {
			writeError(w, http.StatusNotFound, "vm not found")
			return
		}
		writeJSON(w, http.StatusOK, tagView(store, vm))
	}
}

// GET /api/storage[?host=<id>] — list storage pools.
func handleGetStorage(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		hostID := r.URL.Query().Get("host")
		pools := store.GetStorage(hostID)
		if pools == nil {
			pools = []*models.StoragePool{}
		}
		writeJSON(w, http.StatusOK, pools)
	}
}

// sameCommand reports whether a request with a known request_id repeats the
// command that was recorded under it. asked holds the parameters as the client
// sent them; the ones the server sets itself can differ between two attempts.
func sameCommand(e *models.CommandLogEntry, action, actorID string, req models.APICommandRequest, asked map[string]string) bool {
	if e.Action != action || e.ActorID != "" && e.ActorID != actorID || e.HostID != req.HostID || e.VMUUID != req.VMUUID || e.VMName != req.VMName {
		return false
	}
	recorded := maps.Clone(e.Params)
	asked = maps.Clone(asked)
	for _, key := range []string{"grant", "destination_agent_port", "migration_transport", "strict_host_key", "stream_tls"} {
		delete(recorded, key)
		delete(asked, key)
	}
	return maps.Equal(recorded, asked)
}

// plainKey is what a name in a map from outside may look like. The names become
// field names in MongoDB, which does not take all of them: one that it refuses
// would stop all saving.
var plainKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// POST /api/command — proxy a lifecycle command to the target agent.
// auditedParams says for each action which of its parameters the audit event
// records, and under which name.
var auditedParams = func() map[string]map[string]string {
	same := func(names ...string) map[string]string {
		m := map[string]string{}
		for _, name := range names {
			m[name] = name
		}
		return m
	}
	snapshot := same("name")
	return map[string]map[string]string{
		"SNAPSHOT":        snapshot,
		"REVERT_SNAPSHOT": snapshot,
		"DELETE_SNAPSHOT": snapshot,
		"CHANGE_MEDIA":    same("media_action", "target", "path"),
		"EDIT_VM":         same("vcpus", "mem_mb", "autostart", "boot_dev", "cpu_mode", "video_model", "allow_shutdown"),
		"MIGRATE":         same("copy_storage"),
		"OFFLINE_MIGRATE": same("target_pool", "new_vm_name", "regenerate_mac", "keep_raw", "discard_snapshots"),
	}
}()

func handleCommand(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}

		var req models.APICommandRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}

		for key := range req.Params {
			if !plainKey.MatchString(key) {
				writeError(w, http.StatusBadRequest, "params has a name that no action knows")
				return
			}
		}
		if req.RequestID = cmp.Or(req.RequestID, r.Header.Get("X-Request-Id")); len(req.RequestID) > 256 {
			writeError(w, http.StatusBadRequest, "request_id can have 256 characters at most")
			return
		}

		action := strings.ToUpper(req.Action)

		// Request-ID substrate (v5.32.17+, Tier S #4).
		//
		//   1. Client may supply a request_id (X-Request-Id header or
		//      body field) to opt into idempotent retries. If absent,
		//      server mints one and echoes it on the response.
		//   2. Server records a "pending" entry in the command log
		//      BEFORE dispatching to the agent. Log is durable — any
		//      crash mid-flight leaves a pending row the boot
		//      reconciler can drive to terminal state.
		//   3. Agent's outcome cache (keyed on request_id) returns
		//      the cached reply on replay, so a dropped response +
		//      client retry doesn't double-execute the command.
		if req.RequestID == "" {
			req.RequestID = NewRequestID()
		}
		w.Header().Set("X-Request-Id", req.RequestID)
		asked := maps.Clone(req.Params) // the server adds to them below
		// Audit this request's observed outcome, never an unconditional success.
		// Pending/unknown is not proof of completion. Keep dispatch, response,
		// reconciliation and authorization behavior unchanged.
		auditOutcome, auditMessage := "failed", "command rejected before dispatch"
		defer func() {
			// Detail tag records which agent was called and which action
			// verb; lifecycle/snapshot ops all funnel through /api/command
			// so the action column alone isn't specific enough.
			detail := map[string]string{"action": action, "host_id": req.HostID, "request_id": req.RequestID, "outcome": auditOutcome}
			for param, key := range auditedParams[action] {
				if v := asked[param]; v != "" {
					detail[key] = strings.ToValidUTF8(v[:min(len(v), 300)], "")
				}
			}
			resource := "vm/" + req.VMUUID
			switch action {
			case "START", "STOP", "FORCESTOP", "RESTART", "POWER_CYCLE":
				audit(store, r, AuditVMAction, resource, detail, auditOutcome == "success", auditMessage)
			case "SNAPSHOT":
				audit(store, r, AuditVMSnapshot, resource, detail, auditOutcome == "success", auditMessage)
			case "CHANGE_MEDIA":
				audit(store, r, AuditVMAction, resource, detail, auditOutcome == "success", auditMessage)
			case "EDIT_VM":
				audit(store, r, AuditVMAction, resource, detail, auditOutcome == "success", auditMessage)
			case "REVERT_SNAPSHOT":
				audit(store, r, AuditVMRevert, resource, detail, auditOutcome == "success", auditMessage)
			case "DELETE_SNAPSHOT":
				audit(store, r, AuditVMSnapDelete, resource, detail, auditOutcome == "success", auditMessage)
			case "MIGRATE", "OFFLINE_MIGRATE":
				// The transport that was used, which may be the server's choice.
				detail["dest"] = resolveHostByIP(store, req.Params["destination"])
				if t := strings.TrimSpace(req.Params["migration_transport"]); t != "" {
					detail["transport"] = t
				}
				if action == "OFFLINE_MIGRATE" {
					detail["mode"] = "offline"
				} else {
					detail["mode"] = "live"
				}
				audit(store, r, AuditMigrationStart, resource, detail, auditOutcome == "success", auditMessage)
			case "DELETE_VM":
				audit(store, r, AuditVMDelete, resource, detail, auditOutcome == "success", auditMessage)
			}
		}()
		var needPerm string
		switch action {
		case "START", "STOP", "FORCESTOP", "RESTART", "POWER_CYCLE":
			needPerm = models.PermVMLifecycle
		case "SNAPSHOT", "REVERT_SNAPSHOT", "DELETE_SNAPSHOT":
			needPerm = models.PermVMSnapshot
		case "MIGRATE", "OFFLINE_MIGRATE":
			needPerm = models.PermVMMigrate
		case "DELETE_VM", "CLOSE_VM_COMMANDS":
			needPerm = models.PermVMDelete
		case "CHANGE_MEDIA", "EDIT_VM":
			// CDROM eject / insert + hardware edits (vcpus, memory) —
			// all covered under vm.edit (Operator role bundle).
			needPerm = models.PermVMEdit
		default:
			writeError(w, http.StatusBadRequest, "unknown action: "+req.Action)
			return
		}

		// RBAC check: the caller's role must grant the matching
		// permission. v5.60.0 — also enforce token-scope narrowing
		// here, matching what requirePerm does for routes with
		// statically-known perms. Pre-v5.60.0 this check only
		// consulted hasPermission(user, perm) and ignored token
		// scopes, so a viewer-scoped token from an admin user could
		// still drive lifecycle actions through /api/command.
		// Surfaced by e2e round 3 RBAC scenario U4.
		u := userFromRequest(r)
		if u == nil {
			writeError(w, http.StatusUnauthorized, "not authenticated")
			return
		}
		if scopes := tokenScopesFromRequest(r); len(scopes) > 0 {
			if !scopeAllows(scopes, needPerm) {
				writeError(w, http.StatusForbidden, "token scope does not include: "+needPerm)
				return
			}
		}
		if !hasPermission(store, u, needPerm) {
			writeError(w, http.StatusForbidden, "missing permission: "+needPerm)
			return
		}

		// Global feature-flag gating. Lifecycle actions are never gated —
		// an admin must always be able to regain control of a VM.
		switch action {
		case "SNAPSHOT", "REVERT_SNAPSHOT", "DELETE_SNAPSHOT":
			if featureBlocked(w, store, "snapshots", "snapshots") {
				return
			}
			// Agents that are not upgraded yet hand the name to virsh, which
			// reads it as an option.
			if strings.HasPrefix(req.Params["name"], "-") {
				writeError(w, http.StatusBadRequest, "a snapshot name must not start with '-'")
				return
			}
		case "MIGRATE", "OFFLINE_MIGRATE":
			if featureBlocked(w, store, "migrations", "VM migrations") {
				return
			}
		case "DELETE_VM":
			if featureBlocked(w, store, "vm_delete", "deleting VMs") {
				return
			}
		}

		agentAddr := store.GetHostAgentAddr(req.HostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found or no agent address")
			return
		}

		var affinityReservation *affinitypolicy.Reservation
		if (action == "MIGRATE" || action == "OFFLINE_MIGRATE") && store.affinityActive() {
			if action == "MIGRATE" {
				if err := store.liveMigrationSource(req, time.Now()); err != nil {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
			}
			dest, err := store.affinityDestination(req.Params["destination"])
			if err != nil {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			q := affinitypolicy.Reservation{RequestID: req.RequestID, UUID: req.VMUUID, Name: req.VMName, Source: req.HostID, Destination: dest, DestinationAddress: req.Params["destination"]}
			warnings, lease, err := store.reserveAffinity(q)
			if err != nil {
				auditMessage = err.Error()
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			defer func() {
				if err := lease.abortPrepared(); err != nil {
					log.Printf("affinity abort: %v", err)
				}
			}()
			if err := store.recheckAffinity(q); err != nil {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			if err := lease.dispatchPossible(); err != nil {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			affinityReservation = &q
			if len(warnings) > 0 {
				w.Header().Set("X-Affinity-Warnings", strings.Join(warnings, "; "))
			}
		}
		// v5.10.1 + v5.11.4: prefer qemu+tls:// (+ signed grants) when
		// both source and destination have an active hypervisor cert.
		// Applies to BOTH live (MIGRATE) and offline (OFFLINE_MIGRATE)
		// so the two paths share one authorisation story. Falls back
		// to legacy qemu+ssh when either side isn't enrolled yet — so
		// a mixed fleet during rollout keeps working.
		if action == "MIGRATE" || action == "OFFLINE_MIGRATE" {
			destHostID := resolveHostByIP(store, req.Params["destination"])
			if req.Params == nil {
				req.Params = map[string]string{}
			}
			// Auto-select unless the operator pinned a transport in
			// the UI (v5.11.4 toggle).
			if req.Params["migration_transport"] == "" {
				req.Params["migration_transport"] = migrationTransport(store, req.HostID, destHostID)
			}
			store.setStreamTLS(req.Params, req.HostID, destHostID)
			// v5.44.0: thread the operator's StrictHostKeyChecking
			// preference through to the agent. The agent reads the
			// param at dispatch time (action_migrate.go calls
			// setSSHStrict) so the SSH-transport path picks up the
			// right `-o StrictHostKeyChecking=yes/no`.
			if store.GetFeatures().SSHStrictHostKeyChecking {
				req.Params["strict_host_key"] = "yes"
			}
			modeLabel := "live"
			if action == "OFFLINE_MIGRATE" {
				modeLabel = "offline"
			}
			if req.Params["migration_transport"] == "tls" {
				log.Printf("migration(%s): %s → %s using qemu+tls://", modeLabel, req.HostID, destHostID)
			}
			// The source agent forwards the grant before the migration; the
			// destination agent records it for its libvirt hook, which
			// refuses every live migration without one, over SSH as well.
			if needsGrant(action, req.Params) && serverGrantSigner != nil && destHostID != "" {
				envelope, grant, gerr := serverGrantSigner.Issue(req.HostID, destHostID, req.VMUUID, req.VMName, modeLabel)
				if gerr != nil {
					log.Printf("grants: issue failed for %s→%s vm=%s: %v", req.HostID, destHostID, req.VMName, gerr)
				} else {
					req.Params["grant"] = envelope
					req.Params["destination_agent_port"] = store.GetHostAgentPort(destHostID)
					auditSystem(store, AuditMigrationGrantIssue, "vm/"+req.VMUUID, map[string]string{
						"grant_id": grant.ID,
						"src":      grant.Source,
						"dst":      grant.Dest,
						"mode":     grant.Mode,
						"ttl":      fmt.Sprintf("%ds", grant.ExpiresAt-grant.IssuedAt),
					}, true, "")
				}
			}
		}
		agentCmd := models.CommandRequest{
			RequestID: req.RequestID,
			Action:    action,
			VMName:    req.VMName,
			VMUUID:    req.VMUUID,
			Params:    req.Params,
		}

		// Record the pending entry BEFORE the agent call so a server
		// crash mid-flight leaves a durable row for the boot
		// reconciler. If the same request_id was already seen, short-
		// circuit to the cached outcome — the caller is retrying a
		// command we already resolved.
		actorID := ""
		if u != nil {
			actorID = u.ID
		}
		// v5.48.1 (PR-3c): a second mutating action on the same VM is
		// refused while one is still in flight.
		existing, replay, conflict := store.commandLog.Admit(&models.CommandLogEntry{
			RequestID:   req.RequestID,
			Action:      action,
			HostID:      req.HostID,
			VMUUID:      req.VMUUID,
			VMName:      req.VMName,
			Params:      req.Params,
			ActorID:     actorID,
			SubmittedAt: time.Now(),
			Outcome:     "pending",
		})
		if conflict != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":                  "another action is already in flight for this target",
				"conflicting_request_id": conflict.RequestID,
				"conflicting_action":     conflict.Action,
				"submitted_at":           conflict.SubmittedAt,
			})
			return
		}
		if !replay {
			store.AsyncSave()
		}
		if replay && !sameCommand(existing, action, actorID, req, asked) {
			auditMessage = "request_id was already used for another command"
			writeError(w, http.StatusConflict, auditMessage)
			return
		}
		if replay && existing.Outcome != "pending" {
			// Prior call already finished. Return the cached outcome
			// verbatim. Never re-drive the agent — that's the whole
			// point of the idempotency cache.
			log.Printf("command: replay from cache req_id=%s action=%s outcome=%s", req.RequestID, action, existing.Outcome)
			w.Header().Set("X-Command-Replayed", "true")
			w.Header().Set("Content-Type", "application/json")
			status := existing.StatusCode
			if status == 0 {
				status = http.StatusOK
			}
			auditOutcome, auditMessage = existing.Outcome, existing.Message
			if auditOutcome == "success" && (status < 200 || status >= 300) {
				auditOutcome = "failed"
			}
			if auditOutcome == "success" {
				auditMessage = ""
			} else if auditMessage == "" {
				auditMessage = "command outcome: " + auditOutcome
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(models.CommandResponse{
				RequestID: existing.RequestID,
				Replayed:  true,
				Success:   existing.Outcome == "success",
				Message:   existing.Message,
			})
			return
		}

		// A command refused below never reaches the agent. Left pending, it
		// would lock the VM, and a migration its hosts, against later commands.
		var migRec *models.MigrationRecord
		dispatched := false
		defer func() {
			if dispatched {
				return
			}
			if migRec != nil {
				store.FinalizeMigration(migRec, "failed", auditMessage)
			}
			if !replay { // a retry says nothing about the first attempt
				store.commandLog.Update(req.RequestID, "failed", auditMessage, http.StatusConflict, false)
			}
		}()
		refuse := func(msg string) {
			auditMessage = msg
			writeError(w, http.StatusConflict, msg)
		}

		if !replay && action != "CLOSE_VM_COMMANDS" {
			name := req.VMName
			if vm := store.GetVMByUUID(req.VMUUID); name == "" && vm != nil {
				name = vm.Name
			}
			if m := store.migrationOf(req.HostID, name); m != nil {
				refuse(beingMigrated(m))
				return
			}
		}

		// A power cycle starts even a stopped VM. Snapshot revert can
		// restore a running guest. Keep shutdown available for recovery.
		switch action {
		case "START", "POWER_CYCLE", "REVERT_SNAPSHOT":
			uuid, peer := store.powerTarget(req, time.Now())
			// A pending name-only request may already have reached a
			// different VM. Never resolve it again for dispatch.
			if replay && (req.VMUUID == "" || peer != peerAbsent) {
				auditOutcome, auditMessage = "pending", "command outcome pending"
				writeJSON(w, http.StatusAccepted, map[string]string{
					"request_id": req.RequestID, "status": "pending",
					"message": "Command outcome is pending. Check task status before retrying.",
				})
				return
			}
			if uuid == "" {
				refuse("Cannot verify this VM on the selected host. Refresh inventory and retry with its UUID.")
				return
			}
			if peer != peerAbsent {
				if peer == peerUnconfirmed {
					refuse("VM UUID conflict across multiple hosts. An offline host may still be running this VM. Verify ownership independently and restore reporting to confirm the duplicate is gone before retrying.")
					return
				}
				refuse("VM UUID conflict across multiple hosts. Check migration history and verify which copy to keep. Wait for inventory to refresh before retrying.")
				return
			}
			agentCmd.VMUUID = uuid
		}

		// Do not reinterpret completed replays or overwrite an uncertain pending
		// outcome when telemetry changes. New live requests must pass admission;
		// the agent revalidates native state when execution actually begins.
		if action == "MIGRATE" && replay {
			auditOutcome, auditMessage = "pending", "command outcome pending"
			// A pending retry is not permission to start a second migration or
			// reinterpret telemetry as its outcome. The reconciler owns it.
			writeJSON(w, http.StatusAccepted, map[string]string{
				"request_id": req.RequestID, "status": "pending",
				"message": "Live migration outcome is pending; check task status before submitting a new request.",
			})
			return
		}
		if action == "MIGRATE" {
			if err := store.liveMigrationSource(req, time.Now()); err != nil {
				refuse(err.Error())
				return
			}
		}

		if affinityReservation != nil {
			if err := store.recheckAffinity(*affinityReservation); err != nil {
				refuse(err.Error())
				return
			}
		}
		url := fmt.Sprintf("http://%s/command", agentAddr)
		log.Printf("command: %s → %s  vm=%s  req_id=%s", action, agentAddr, req.VMName, req.RequestID)

		// Track migrations in the store so the Migrations summary page
		// reflects in-flight + historical state without the React SPA
		// needing to POST /api/migrations/record explicitly.
		if action == "MIGRATE" || action == "OFFLINE_MIGRATE" {
			mode := "offline"
			if action == "MIGRATE" {
				mode = "live"
			}
			destHost := resolveHostByIP(store, req.Params["destination"])
			// The VM and its data go to this address, and the agent puts it into
			// commands that run as root.
			if h := store.GetHost(destHost); h == nil || h.IP == "" || h.IP != req.Params["destination"] {
				refuse("the destination is not the address of a hypervisor in the list")
				return
			}
			if destHost == req.HostID {
				refuse("the VM is already on this host")
				return
			}
			// Maintenance gate: refuse migrations INTO a host that's
			// draining for patch/reboot. The whole point of maintenance
			// mode is to move workload off the host, not onto it.
			if store.IsHostInMaintenance(destHost) {
				refuse("destination host " + destHost + " is in maintenance mode — pick a different target")
				return
			}
			// v5.11.4: both live and offline honour the server's auto-
			// selected transport (or the operator's pin). Legacy
			// behaviour was "offline always ssh" but offline now
			// participates in the grant workflow when both hosts are
			// mTLS-ready, so the record should reflect that.
			transport := req.Params["migration_transport"]
			if transport == "" {
				transport = "ssh"
			}
			rec := &models.MigrationRecord{
				RequestID:  req.RequestID,
				ID:         fmt.Sprintf("%s-%d", req.VMName, time.Now().UnixNano()),
				VMName:     req.VMName,
				VMUUID:     req.VMUUID,
				SourceHost: req.HostID,
				DestHost:   destHost,
				Mode:       mode,
				Transport:  transport,
				Status:     "running",
				StartedAt:  time.Now().Unix(),
				Phase:      "starting",
				Progress:   0,
			}
			if err := store.startMigration(rec); err != nil {
				refuse(err.Error())
				return
			}
			migRec = rec
			// v5.29.0: hand the agent the server-generated migration_id so
			// it can open a gRPC StreamMigrationProgress stream and push
			// phase/progress frames in real time. Without this the agent
			// has no way to correlate frames back to the server's record.
			agentCmd.Params["migration_id"] = migRec.ID
		}

		body, _ := json.Marshal(agentCmd)
		timeout := commandTimeout(action, req.Params)
		client := store.newAgentClient(req.HostID, timeout)
		if affinityReservation != nil {
			if err := store.recheckAffinity(*affinityReservation); err != nil {
				refuse(err.Error())
				return
			}
			if store.GetHostAgentAddr(req.HostID) != agentAddr {
				refuse("affinity source address changed before dispatch")
				return
			}
		}
		dispatched = true
		if action == "OFFLINE_MIGRATE" {
			// Offline migrations run async on the agent; mirror the
			// /migrate-status feed onto the record until terminal.
			store.goWork("migration-poll", func() { pollMigrationStatus(store, migRec, agentAddr) })
		}
		resp, err := client.Post(url, "application/json", bytes.NewReader(body))
		if err != nil {
			// Transport / deadline failures don't tell us whether the
			// agent applied the command — we just lost the response.
			// A migration goes on without us, so its record follows the
			// agent's /migrate-status (offline ones have their poller).
			// The command-log entry stays "pending" with InflightUntil
			// set so the v5.47.2+ reconciler can resolve it from the
			// agent's outcome cache. Pre-5.47.2 agents respond 404 on
			// /command-outcome → we fall back to the existing 45-min
			// stranded sweep.
			if migRec != nil {
				if neverSent(err) {
					finalizeMigration(store, migRec, "failed", "agent unreachable: "+err.Error())
				} else if action == "MIGRATE" {
					store.goWork("migration-follow", func() { followMigrations(serverContext(), store, migRec) })
				}
			}
			if neverSent(err) && replay {
				// This says nothing about the first attempt, which may be at work.
				auditOutcome, auditMessage = "pending", "retry did not reach the agent; outcome of the first attempt pending"
				writeError(w, http.StatusBadGateway, "agent unreachable: "+err.Error()+"; the first attempt of this command may still be running. Recent Tasks shows the result when it is known")
				return
			}
			if neverSent(err) {
				// Nothing has happened, so nothing keeps the VM busy.
				auditOutcome, auditMessage = "failed", "agent unreachable: "+err.Error()
				if store.commandLog.Update(req.RequestID, "failed", auditMessage, 0, false) {
					notifyTaskOutcome(store, existing, "failed", auditMessage)
				}
				writeError(w, http.StatusBadGateway, auditMessage)
				return
			}
			deadline := time.Now().Add(outcomeReconcileWindow)
			auditOutcome, auditMessage = "pending", "agent response unavailable; outcome pending"
			store.commandLog.MarkPending(req.RequestID, deadline, "agent call timed out: "+err.Error()+"; outcome will be reconciled")
			writeError(w, http.StatusBadGateway, "no answer from the agent on "+req.HostID+"; the command may still be running. Recent Tasks shows the result when it is known ("+err.Error()+")")
			return
		}
		defer resp.Body.Close()

		respBody, responseReadErr := io.ReadAll(resp.Body)
		// Resolve the command log outcome. 2xx → success. 4xx →
		// failed (agent intentionally rejected the request). 5xx →
		// pending: agent had an internal error, which doesn't tell us
		// whether the underlying libvirt operation actually applied,
		// so we let the reconciler resolve it the same way as a
		// transport error. Agent signals cache-replay via
		// X-Command-Replayed header; mirror onto the log + response
		// for the audit trail.
		var parsedResp struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(respBody, &parsedResp)
		msg := parsedResp.Message
		if msg == "" && resp.StatusCode >= 400 {
			msg = strings.TrimSpace(string(respBody))
		}
		replayed := resp.Header.Get("X-Command-Replayed") == "true"
		// v5.55.5: peek at the body's explicit `success` flag — when
		// the agent returns a parseable response declaring success=false
		// (e.g. "Domain is already active", "DELETE_SNAPSHOT requires
		// params.name"), treat as terminal `failed` regardless of HTTP
		// status. Without this, the agent's `respondWithFlags` returning
		// 500-with-body-success-false used to send the entry to
		// MarkPending with InflightUntil=now+30m, locking the VM for
		// every other action behind a 409 conflict while the reconciler
		// caught up. The body has the answer — use it.
		var bodySuccess struct {
			Success *bool `json:"success"`
		}
		hasExplicitOutcome := json.Unmarshal(respBody, &bodySuccess) == nil && bodySuccess.Success != nil
		switch {
		case resp.StatusCode == http.StatusAccepted:
			auditOutcome, auditMessage = "pending", "agent accepted; outcome pending"
			// v5.48 PR-2e: agent accepted the action and will run
			// it asynchronously. Server treats this as pending; the
			// PR-1c reconciler polls /command-outcome to recover
			// the terminal state once the agent completes.
			deadline := time.Now().Add(outcomeReconcileWindow)
			store.commandLog.MarkPending(req.RequestID, deadline, "agent accepted async (202); outcome will be reconciled")
		case hasExplicitOutcome && !*bodySuccess.Success:
			auditOutcome, auditMessage = "failed", msg
			// Deterministic application error — agent has a body and
			// has declared the operation failed. Terminal.
			if store.commandLog.Update(req.RequestID, "failed", msg, resp.StatusCode, replayed) {
				notifyTaskOutcome(store, existing, "failed", msg)
			}
		case hasExplicitOutcome && *bodySuccess.Success:
			auditOutcome, auditMessage = "success", ""
			// Body says success=true. Trust it.
			if store.commandLog.Update(req.RequestID, "success", msg, resp.StatusCode, replayed) {
				notifyTaskOutcome(store, existing, "success", msg)
			}
		case resp.StatusCode >= 500:
			auditOutcome, auditMessage = "pending", "agent error; outcome pending"
			// 5xx without an explicit body outcome: genuine transport /
			// internal failure where the agent didn't get a chance to
			// frame its answer. Keep pending and let the reconciler
			// query /command-outcome.
			deadline := time.Now().Add(outcomeReconcileWindow)
			store.commandLog.MarkPending(req.RequestID, deadline, "agent returned "+strconv.Itoa(resp.StatusCode)+": "+msg+"; outcome will be reconciled")
		case resp.StatusCode >= 400:
			auditOutcome, auditMessage = "failed", msg
			if store.commandLog.Update(req.RequestID, "failed", msg, resp.StatusCode, replayed) {
				notifyTaskOutcome(store, existing, "failed", msg)
			}
		default:
			auditOutcome, auditMessage = "success", ""
			if store.commandLog.Update(req.RequestID, "success", msg, resp.StatusCode, replayed) {
				notifyTaskOutcome(store, existing, "success", msg)
			}
		}
		if auditOutcome == "success" && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
			auditOutcome, auditMessage = "failed", "agent HTTP response: "+strconv.Itoa(resp.StatusCode)
		}
		if responseReadErr != nil {
			auditOutcome, auditMessage = "pending", "agent response incomplete; outcome unconfirmed"
		}
		if auditOutcome == "failed" && auditMessage == "" {
			auditMessage = "agent rejected command"
		}

		if replayed {
			w.Header().Set("X-Command-Replayed", "true")
		}
		// Live migrations are synchronous in the agent — the response
		// arrives only when virsh migrate finishes (or errors). Offline
		// migrations return immediately and the poller takes over from
		// here, unless the agent refused.
		if migRec != nil && action == "OFFLINE_MIGRATE" && auditOutcome == "failed" {
			finalizeMigration(store, migRec, "failed", auditMessage)
		}
		if migRec != nil && action == "MIGRATE" && resp.StatusCode != http.StatusAccepted {
			if refusal := agentRefusal(resp.StatusCode, respBody); refusal != "" {
				finalizeMigration(store, migRec, "failed", refusal)
			} else {
				finalizeMigration(store, migRec, "complete", cmp.Or(msg, "live migration finished"))
			}
		}
		// v5.27.7: EDIT_VM + CHANGE_MEDIA return UpdatedFields in the
		// response body. Apply them to the in-memory VM record now so
		// the SPA's query-invalidation picks up fresh state instead of
		// waiting 30 s for the next telemetry tick.
		if resp.StatusCode < 400 && (action == "EDIT_VM" || action == "CHANGE_MEDIA") {
			var parsed struct {
				UpdatedFields map[string]any `json:"updated_fields"`
			}
			if err := json.Unmarshal(respBody, &parsed); err == nil && len(parsed.UpdatedFields) > 0 {
				store.ApplyVMFieldUpdates(req.HostID, req.VMUUID, req.VMName, parsed.UpdatedFields)
			}
		}
		if resp.StatusCode >= 400 && !json.Valid(respBody) {
			// Agents refuse some requests in plain text.
			respBody, _ = json.Marshal(map[string]string{"error": msg})
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(relayedStatus(resp.StatusCode))
		w.Write(respBody)
	}
}

// commandTimeout is how long the server waits for the agent to answer a
// command. The agent answers when the action is done. If it takes longer still,
// the command stays pending and its result is asked for later. A host that is
// down is noticed sooner, see agentTransport.
func commandTimeout(action string, params map[string]string) time.Duration {
	switch strings.ToUpper(action) {
	case "MIGRATE", "OFFLINE_MIGRATE":
		return 30 * time.Minute // the record follows the migration after this
	case "EDIT_VM":
		if strings.EqualFold(params["allow_shutdown"], "true") {
			return 10 * time.Minute // shutdown, edit, start
		}
	case "SNAPSHOT", "REVERT_SNAPSHOT", "DELETE_SNAPSHOT":
		return 6 * time.Minute // the memory of the VM is written or read, or disks are merged
	case "POWER_CYCLE":
		return 3 * time.Minute // a minute for the guest to shut down, start
	}
	return 90 * time.Second
}

// resolveHostByIP returns the host ID matching the given IP, or the IP
// itself when no host is known. Used to fill the dest_host field on a
// migration record when the client only supplies a destination IP.
func resolveHostByIP(store *Store, ip string) string {
	if ip == "" {
		return ""
	}
	for _, h := range store.GetHosts() {
		if h.IP == ip {
			return h.ID
		}
	}
	return ip
}

// migrationTransport is the way a migration takes when nobody chose one: mTLS
// if both hosts have a certificate, else SSH.
func migrationTransport(store *Store, source, destination string) string {
	if destination != "" && store.HostMTLSReady(source) && store.HostMTLSReady(destination) {
		return "tls"
	}
	return "ssh"
}

// needsGrant is false only for an offline migration over SSH: that copies the
// disks itself, so the libvirt hook of the destination is not asked.
func needsGrant(action string, params map[string]string) bool {
	return action == "MIGRATE" || params["migration_transport"] == "tls"
}

// finalizeMigration stamps a record as complete or failed and
// re-publishes it through the store so SSE clients see the terminal
// state. The field mutations + slice upsert run in one critical
// section inside Store.FinalizeMigration — no torn-read window
// (Tier 1 P0.2, v5.36).
//
// v5.50.3+: also resolves the matching command-log entry (looked up
// by MigrationRecord.RequestID) so the VM's per-target lock releases
// the moment the migration's terminal state is recorded. Without this,
// a migration that finishes in 154 s could keep the VM 409-locked
// for the full 45-min `pendingReconcileAge` window, blocking unrelated
// operations like snapshots.
func finalizeMigration(store *Store, rec *models.MigrationRecord, status, detail string) {
	store.FinalizeMigration(rec, status, detail)
	// Mirror the migration's terminal status onto the command-log entry
	// that started it. Map "complete" → "success", "failed" → "failed",
	// "cancelled" → "cancelled". No-op when the record has no RequestID
	// (internal pathway or pre-v5.50.3 record) or the command-log entry
	// has already been resolved by some other path (Update is a no-op
	// when the entry is already terminal).
	if rec.RequestID != "" && store.commandLog != nil {
		clOutcome := status
		if status == "complete" {
			clOutcome = "success"
		}
		clMsg := detail
		if clMsg == "" {
			clMsg = "resolved by finalizeMigration: " + status
		}
		store.commandLog.Update(rec.RequestID, clOutcome, clMsg, 0, false)
	}
	// Terminal migration → force a synchronous Save so a crash in
	// the next 30 s doesn't lose the terminal flip. The 30 s save
	// ticker would eventually catch it, but migration terminals are
	// exactly the records operators page on — worth paying a blocking
	// Mongo round-trip here. Tier S #3, v5.32.19.
	store.Save()
}

// pollMigrationStatus polls the source agent's /migrate-status endpoint
// every second and mirrors phase/progress/detail onto the in-store
// migrationPollerClaims is the set of migration IDs currently being
// polled. A fresh handleCommand goroutine and a boot-reconciler
// retry could otherwise race — each writing to the same
// MigrationRecord, each calling finalizeMigration, firing duplicate
// terminal audit events. Tier S #6, v5.32.18.
var migrationPollerClaims struct {
	mu sync.Mutex
	m  map[string]struct{}
}

func claimMigrationPoller(id string) bool {
	migrationPollerClaims.mu.Lock()
	defer migrationPollerClaims.mu.Unlock()
	if migrationPollerClaims.m == nil {
		migrationPollerClaims.m = make(map[string]struct{})
	}
	if _, ok := migrationPollerClaims.m[id]; ok {
		return false
	}
	migrationPollerClaims.m[id] = struct{}{}
	return true
}

func releaseMigrationPoller(id string) {
	migrationPollerClaims.mu.Lock()
	defer migrationPollerClaims.mu.Unlock()
	delete(migrationPollerClaims.m, id)
}

const (
	migrationPollInterval = time.Second
	// How long an agent may take from accepting a migration to reporting it.
	migrationStartGrace = 30 * time.Second
)

// migration record. Stops when the agent reports the migration is no
// longer Active, or has not answered for 90 minutes. A copy may take longer.
func pollMigrationStatus(store *Store, rec *models.MigrationRecord, agentAddr string) {
	pollMigrationStatusEvery(store, rec, agentAddr, migrationPollInterval, migrationStartGrace, strandedTimeout)
}

func pollMigrationStatusEvery(store *Store, rec *models.MigrationRecord, agentAddr string, interval, startGrace, silence time.Duration) {
	if !claimMigrationPoller(rec.ID) {
		log.Printf("migration-poller: already polling id=%s vm=%s — second claim refused", rec.ID, rec.VMName)
		return
	}
	defer releaseMigrationPoller(rec.ID)
	// v5.60.18 — honour the process shutdown context so SIGTERM
	// during a long migration doesn't leave a 90-min goroutine
	// looping against a half-torn-down store. Use serverCtx (set
	// in main.go) so the poller terminates cleanly when the
	// server is told to stop. Pre-fix the goroutine could outlive
	// the HTTP server and call finalizeMigration → Save() against
	// a store whose backend may already be closed.
	ctx := serverCtx
	if ctx == nil {
		ctx = context.Background()
	}
	started := time.Now()
	lastAnswer := started
	seen := false
	client := store.newAgentClient(rec.SourceHost, 4*time.Second)
	url := fmt.Sprintf("http://%s/migrate-status", agentAddr)
	for time.Since(lastAnswer) < silence {
		select {
		case <-ctx.Done():
			log.Printf("migration-poller: context cancelled mid-poll id=%s vm=%s", rec.ID, rec.VMName)
			return
		case <-time.After(interval):
		}
		if !store.migrationRunning(rec) {
			return // the agent refused it, or reported its end another way
		}
		resp, err := client.Get(url)
		if err != nil {
			continue
		}
		var s struct {
			Active   bool   `json:"active"`
			ID       string `json:"migration_id"`
			VMName   string `json:"vm_name"`
			Phase    string `json:"phase"`
			Progress int    `json:"progress"`
			Detail   string `json:"detail"`
			Error    string `json:"error"`
		}
		err = json.NewDecoder(resp.Body).Decode(&s)
		resp.Body.Close()
		if err != nil {
			continue
		}
		lastAnswer = time.Now()
		// The agent reports only its most recent migration. Before this one
		// begins, and after another one has begun, that is not ours. Agents
		// that do not know the ID are matched by the VM's name.
		if s.ID != rec.ID && (s.ID != "" || s.VMName != rec.VMName) {
			if seen {
				finalizeMigration(store, rec, "failed", "the agent no longer reports this migration; check on which host the VM is")
				return
			}
			if time.Since(started) > startGrace {
				finalizeMigration(store, rec, "failed", "the agent did not start this migration")
				return
			}
			continue
		}
		seen = true
		if !s.Active {
			switch s.Phase {
			case "complete":
				finalizeMigration(store, rec, "complete", s.Detail)
			case "failed":
				detail := s.Error
				if detail == "" {
					detail = s.Detail
				}
				finalizeMigration(store, rec, "failed", detail)
			default:
				finalizeMigration(store, rec, "failed", "lost contact with agent migration status")
			}
			return
		}
		store.UpdateMigrationProgress(rec, s.Phase, s.Progress, s.Detail)
	}
	finalizeMigration(store, rec, "failed", "The source agent cannot be reached; check on which host the VM is")
}

const maxVMNote = 64 << 10

// POST /api/vms/notes — update the editable notes field for a VM, keyed by UUID.
func handleVMNotes(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		var req struct {
			UUID  string `json:"uuid"`
			Notes string `json:"notes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
			return
		}
		if req.UUID == "" {
			writeError(w, http.StatusBadRequest, "uuid required")
			return
		}
		if len(req.Notes) > maxVMNote {
			writeError(w, http.StatusRequestEntityTooLarge, "a note can have 64 KiB at most")
			return
		}
		if store.GetVMByUUID(req.UUID) == nil {
			writeError(w, http.StatusNotFound, "vm not found")
			return
		}
		store.SetVMNotes(req.UUID, req.Notes)
		audit(store, r, AuditVMNotes, "vm/"+req.UUID, map[string]string{"chars": strconv.Itoa(len(req.Notes))}, true, "")
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// POST /api/guest-telemetry — receives a report from a kvm-tools daemon running in a guest.
func handleGuestTelemetry(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		var p models.GuestTelemetryPayload
		raw, readErr := io.ReadAll(io.LimitReader(r.Body, (8<<20)+1))
		var fields map[string]json.RawMessage
		valid := readErr == nil && len(raw) <= 8<<20 && uniqueJSONKeys(raw) == nil && json.Unmarshal(raw, &fields) == nil
		for key, value := range fields {
			if strings.EqualFold(key, "grow_v1") && (key != "grow_v1" || bytes.Equal(bytes.TrimSpace(value), []byte("null"))) {
				valid = false
			}
		}
		if !valid || json.Unmarshal(raw, &p) != nil {
			writeError(w, http.StatusBadRequest, "invalid guest report JSON")
			return
		}
		if p.VMUUID == "" {
			writeError(w, http.StatusBadRequest, "vm_uuid required")
			return
		}
		originalUUID := p.VMUUID
		canonical, err := store.ApplyGuestTelemetry(&p)
		if errors.Is(err, errUnknownGuestVM) {
			writeError(w, http.StatusNotFound, err.Error())
			return
		}
		if err != nil {
			writeError(w, http.StatusConflict, "guest report refused: incompatible retained data or unavailable persistence preflight")
			return
		}
		log.Printf("guest-telemetry: uuid=%s host=%s os=%q kvm-tools=%s", canonical, p.Hostname, p.OS, p.KVMToolsVersion)
		reply := map[string]any{"status": "ok"}
		if p.GrowV1 != nil {
			if canonical != originalUUID {
				reply["grow_status"] = "refused_identity"
			} else {
				request, err := store.ProcessGrowReport(canonical, *p.GrowV1)
				if err != nil {
					reply["grow_status"] = "refused_or_recovery_fenced"
				} else if request != nil {
					reply["grow_request_v1"] = request
				}
			}
		}
		updateID, offer, offerErr := store.OfferGuestUpdate(canonical, p.UpdateOS, p.Arch, kvmToolsBinaryURL(r, p.UpdateOS))
		if updateID != "" {
			reply["update_request_id"] = updateID
		}
		if offerErr != nil {
			reply["update_status"] = "unconfirmed_or_recovery_fenced"
		}
		if offer != "" {
			reply["update_url"] = offer
			reply["update_status"] = "offered_unconfirmed"
		}

		// Echo the canonical UUID when it differs from what the guest
		// claimed — the client caches this to local disk and pins it
		// for subsequent reports, fixing cloned-VM DMI UUID collisions
		// without operator intervention.
		if !strings.EqualFold(canonical, originalUUID) {
			reply["canonical_uuid"] = canonical
		}
		writeJSON(w, http.StatusOK, reply)
	}
}

// kvmToolsBinaryURL constructs the server download URL. Guest update offers
// separately require explicit linux/windows and amd64 telemetry before delivery.
// The install-information endpoint retains the default Linux URL.
func kvmToolsBinaryURL(r *http.Request, guestOS string) string {
	if env := os.Getenv("KVM_TOOLS_BINARY_URL"); env != "" {
		return env
	}
	scheme := "http"
	if browserUsesTLS(r) {
		scheme = "https"
	}
	binary := "kvm-tools-linux-amd64"
	if strings.Contains(strings.ToLower(guestOS), "windows") {
		binary = "kvm-tools-windows-amd64.exe"
	}
	return fmt.Sprintf("%s://%s/downloads/%s", scheme, r.Host, binary)
}

// GET /api/kvm-tools/version — returns the kvm-tools build the server
// is shipping (== the committed VERSION). UI uses this to mark guest
// daemons as "outdated".
func handleKVMToolsVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"version": Version,
		// Empty guestOS → defaults to linux/amd64, which is what
		// the SPA uses for the "Linux install one-liner". Windows
		// guests hit the OS-aware path during self-update instead.
		"binary_url": kvmToolsBinaryURL(r, ""),
	})
}

// POST admits a durable request; GET inspects it without repeating an offer.
func handleKVMToolsUpdate(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			result, err := store.GuestUpdateStatus(r.URL.Query().Get("request_id"))
			if err != nil {
				writeError(w, http.StatusNotFound, "unknown update request")
				return
			}
			writeJSON(w, http.StatusOK, result)
			return
		}
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "GET or POST only")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 8193))
		if err != nil || len(raw) > 8192 || uniqueJSONKeys(raw) != nil {
			writeError(w, 400, "invalid update request")
			return
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 || fields["request_id"] == nil || fields["uuids"] == nil {
			writeError(w, 400, "request_id and uuids required")
			return
		}
		var req struct {
			ID    string   `json:"request_id"`
			UUIDs []string `json:"uuids"`
		}
		if json.Unmarshal(raw, &req) != nil {
			writeError(w, 400, "invalid update request types")
			return
		}
		result, err := store.QueueGuestUpdate(req.ID, req.UUIDs)
		detail := map[string]string{"vms": clip(strings.Join(req.UUIDs, ","), 2048)}
		if err != nil {
			audit(store, r, AuditKVMToolsQueue, "request/"+clip(req.ID, 128), detail, false, err.Error())
		} else {
			audit(store, r, AuditKVMToolsQueue, "request/"+req.ID, detail, true, "")
		}
		var repeated guestUpdateRepeated
		var byHand guestUpdateByHand
		if errors.As(err, &repeated) || errors.As(err, &byHand) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if err != nil {
			writeError(w, 409, "update request refused or persistence uncertain; inspect the same request_id before retrying")
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

// GET /api/vms/snapshots?host=<id>&vm=<name> — proxy the agent's snapshot list.
func handleVMSnapshots(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		hostID := r.URL.Query().Get("host")
		vmName := r.URL.Query().Get("vm")
		if hostID == "" || vmName == "" {
			writeError(w, http.StatusBadRequest, "host and vm query params required")
			return
		}

		agentAddr := store.GetHostAgentAddr(hostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found or no agent address")
			return
		}

		upstream := fmt.Sprintf("http://%s/snapshots/%s", agentAddr, url.PathEscape(vmName))
		client := store.newAgentClient(hostID, 10*time.Second)
		resp, err := client.Get(upstream)
		if err != nil {
			writeError(w, http.StatusBadGateway, "agent unreachable: "+err.Error())
			return
		}
		defer resp.Body.Close()
		if agentReadAuthenticationError(w, resp.StatusCode) {
			return
		}

		body, _ := io.ReadAll(resp.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(relayedStatus(resp.StatusCode))
		w.Write(body)
	}
}

// GET /api/migrations — list all migration records.
func handleGetMigrations(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, store.GetMigrations())
	}
}

// POST /api/migrations — upsert a migration record (called by the command handler).
func handlePostMigration(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		var rec models.MigrationRecord
		if err := json.NewDecoder(r.Body).Decode(&rec); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		store.AddMigration(&rec)
		audit(store, r, AuditMigrationRecord, "migration/"+rec.ID, map[string]string{
			"vm": rec.VMName, "source": rec.SourceHost, "destination": rec.DestHost, "status": rec.Status,
		}, true, "")
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// GET /api/storage/browse?host=<id>&path=<dir> — proxy file listing from agent.
func handleStorageBrowse(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hostID := r.URL.Query().Get("host")
		path := r.URL.Query().Get("path")
		if hostID == "" {
			writeError(w, http.StatusBadRequest, "host required")
			return
		}
		agentAddr := store.GetHostAgentAddr(hostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		url := fmt.Sprintf("http://%s/storage-browse?path=%s", agentAddr, url.QueryEscape(path))
		client := store.newAgentClient(hostID, 10*time.Second)
		resp, err := client.Get(url)
		if err != nil {
			writeError(w, http.StatusBadGateway, "agent unreachable")
			return
		}
		defer resp.Body.Close()
		if agentReadAuthenticationError(w, resp.StatusCode) {
			return
		}
		body, _ := io.ReadAll(resp.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(relayedStatus(resp.StatusCode))
		w.Write(body)
	}
}

// POST /api/storage/upload?host=<id>&path=<dir> — proxy file upload to agent.
func handleStorageUpload(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		if featureBlocked(w, store, "storage_upload", "storage uploads") {
			return
		}
		hostID := r.URL.Query().Get("host")
		path := r.URL.Query().Get("path")
		if hostID == "" || path == "" {
			writeError(w, http.StatusBadRequest, "host and path required")
			return
		}
		agentAddr := store.GetHostAgentAddr(hostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		url := fmt.Sprintf("http://%s/storage-upload?path=%s", agentAddr, url.QueryEscape(path))
		req, err := http.NewRequest(http.MethodPost, url, r.Body)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "build agent request: "+err.Error())
			return
		}
		req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
		proxyStorageChange(store, w, r, req, hostID, path, AuditStorageUpload, 30*time.Minute)
	}
}

// proxyStorageChange sends a file change to the agent, relays the answer and
// records the attempt. path is the file, or for an upload its directory: the
// name is inside the streamed form, so the agent's answer supplies the file.
func proxyStorageChange(store *Store, w http.ResponseWriter, r, req *http.Request, hostID, path, action string, timeout time.Duration) {
	detail := map[string]string{"path": path}
	resp, err := store.newAgentClient(hostID, timeout).Do(req)
	if err != nil {
		audit(store, r, action, "host/"+hostID, detail, false, "agent unreachable: "+err.Error())
		writeError(w, http.StatusBadGateway, "agent unreachable: "+err.Error())
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	ok, errMsg := resp.StatusCode < 400, ""
	if ok {
		var result struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(body, &result) == nil && result.Path != "" {
			detail["path"] = result.Path
		}
	} else {
		errMsg = strings.TrimSpace(string(body))
	}
	audit(store, r, action, "host/"+hostID, detail, ok, errMsg)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(relayedStatus(resp.StatusCode))
	w.Write(body)
}

// DELETE /api/storage/file?host=<id>&path=<file> — proxy file delete to agent.
func handleStorageDelete(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			writeError(w, http.StatusMethodNotAllowed, "DELETE only")
			return
		}
		if featureBlocked(w, store, "storage_delete", "storage file deletion") {
			return
		}
		hostID := r.URL.Query().Get("host")
		path := r.URL.Query().Get("path")
		if hostID == "" || path == "" {
			writeError(w, http.StatusBadRequest, "host and path required")
			return
		}
		agentAddr := store.GetHostAgentAddr(hostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		url := fmt.Sprintf("http://%s/storage-file?path=%s", agentAddr, url.QueryEscape(path))
		req, err := http.NewRequest(http.MethodDelete, url, nil)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "build agent request: "+err.Error())
			return
		}
		// The agent looks at the disks of all its VMs first.
		proxyStorageChange(store, w, r, req, hostID, path, AuditStorageDelete, time.Minute)
	}
}

// GET /api/vm-create-info?host=<id> — proxy VM creation capabilities from agent.
func handleVMCreateInfo(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hostID := r.URL.Query().Get("host")
		if hostID == "" {
			writeError(w, http.StatusBadRequest, "host required")
			return
		}
		agentAddr := store.GetHostAgentAddr(hostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		client := store.newAgentClient(hostID, 15*time.Second)
		resp, err := client.Get(fmt.Sprintf("http://%s/vm-create-info", agentAddr))
		if err != nil {
			writeError(w, http.StatusBadGateway, "agent unreachable")
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(relayedStatus(resp.StatusCode))
		w.Write(body)
	}
}

// POST /api/vm-create?host=<id> — proxy VM creation to agent.
func handleVMCreate(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		if store.affinityActive() {
			writeError(w, http.StatusConflict, "VM creation is unsupported while bounded affinity policy is active")
			return
		}
		if featureBlocked(w, store, "vm_create", "creating VMs") {
			return
		}
		hostID := r.URL.Query().Get("host")
		if hostID == "" {
			writeError(w, http.StatusBadRequest, "host required")
			return
		}
		// Maintenance gate: reject new-VM placement on draining hosts.
		// Mirror of the block in handleCommand's migration path.
		if store.IsHostInMaintenance(hostID) {
			writeError(w, http.StatusConflict,
				"host "+hostID+" is in maintenance mode — choose a different target")
			return
		}
		agentAddr := store.GetHostAgentAddr(hostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		// Buffer the body so we can re-use it for the agent POST while
		// still being able to peek at the VM name for the audit event.
		bodyBytes, _ := io.ReadAll(r.Body)
		var meta struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(bodyBytes, &meta)

		client := store.newAgentClient(hostID, 5*time.Minute)
		resp, err := client.Post(
			fmt.Sprintf("http://%s/vm-create", agentAddr),
			"application/json", bytes.NewReader(bodyBytes))
		if err != nil {
			msg := "agent unreachable: " + err.Error()
			if !neverSent(err) {
				msg = "no answer from the agent; the VM may have been created (" + err.Error() + ")"
			}
			audit(store, r, AuditVMCreate, "vm/"+meta.Name, map[string]string{"host_id": hostID}, false, msg)
			writeError(w, http.StatusBadGateway, msg)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		// Audit the create attempt either way — failures are
		// operationally important too. Resource is "vm/<name>" since
		// we don't know the libvirt UUID until after the agent replies.
		ok := resp.StatusCode < 400
		errMsg := ""
		if !ok {
			errMsg = strings.TrimSpace(string(body))
		}
		audit(store, r, AuditVMCreate, "vm/"+meta.Name, map[string]string{"host_id": hostID}, ok, errMsg)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(relayedStatus(resp.StatusCode))
		w.Write(body)
	}
}

// POST /api/migrations/cancel?id=<migration-id> — ask the source agent to
// abort the in-flight migration. For offline migrations the agent's
// goroutine observes the cancelled context, breaks out of its current
// step, and falls through rollback() which restores the source VM. For
// live migrations the agent runs `virsh domjobabort`: the VM goes on
// running on the source. Cleanup begins after the destination takes
// over. The outcome of source disk cleanup is still unknown then.
func handleCancelMigration(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		id := r.URL.Query().Get("id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "id query param required")
			return
		}
		record := store.migrationByID(id)
		if record == nil {
			writeError(w, http.StatusNotFound, "migration not found")
			return
		}
		store.mu.RLock()
		rec := *record
		store.mu.RUnlock()
		if rec.Status != "running" {
			writeError(w, http.StatusConflict, "migration is not running (status="+rec.Status+")")
			return
		}
		if rec.Phase == "cleanup" {
			writeError(w, http.StatusConflict,
				"too late to cancel — the destination has taken over. Check migration history when cleanup finishes.")
			return
		}
		agentAddr := store.GetHostAgentAddr(rec.SourceHost)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "source agent unreachable")
			return
		}
		detail := map[string]string{"vm": rec.VMName, "phase": rec.Phase}
		refuse := func(status int, msg string) {
			audit(store, r, AuditMigrationCancel, "migration/"+id, detail, false, msg)
			writeError(w, status, msg)
		}
		endpoint := fmt.Sprintf("http://%s/cancel-migrate?vm=%s", agentAddr, url.QueryEscape(rec.VMName))
		resp, err := store.newAgentClient(rec.SourceHost, 10*time.Second).Post(endpoint, "application/json", nil)
		if err != nil {
			refuse(http.StatusBadGateway, "agent unreachable: "+err.Error())
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if refusal := agentRefusal(resp.StatusCode, body); refusal != "" {
			refuse(http.StatusConflict, refusal)
			return
		}
		var answer struct {
			Offline bool `json:"offline"`
		}
		if json.Unmarshal(body, &answer) == nil && answer.Offline && rec.Mode == "live" {
			// Older agents answer this to a live migration, and do nothing.
			refuse(http.StatusConflict, "the agent on "+rec.SourceHost+" cannot cancel a live migration; update it. The migration goes on")
			return
		}
		// The record ends when the agent says that the migration has: it can
		// still complete if the request came too late.
		store.markCancelling(record)
		audit(store, r, AuditMigrationCancel, "migration/"+id, detail, true, "")
		log.Printf("cancel-migration: %s phase=%s mode=%s — agent: %s", rec.VMName, detail["phase"], rec.Mode, strings.TrimSpace(string(body)))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write(body)
	}
}

// POST /api/migrations/force-fail?id=<migration-id> — admin escape
// hatch for a migration record stranded in "running" / "cancelling"
// that the normal cancel flow refuses to touch (e.g. agent crashed
// mid-cleanup). Marks the record "failed" with an explicit
// "manually failed" message, fires the standard terminal
// notification, and writes an audit event. Does NOT talk to the
// agent — the caller has presumably already confirmed the source/
// destination VM state out-of-band. Tier S #12, v5.32.18.
func handleForceFailMigration(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		id := r.URL.Query().Get("id")
		if id == "" {
			writeError(w, http.StatusBadRequest, "id query param required")
			return
		}
		reason := r.URL.Query().Get("reason")
		if reason == "" {
			reason = "manually failed by operator"
		}
		rec := store.migrationByID(id)
		if rec == nil {
			writeError(w, http.StatusNotFound, "migration not found")
			return
		}
		store.mu.RLock()
		status, phase := rec.Status, rec.Phase
		store.mu.RUnlock()
		if isTerminalMigration(status) {
			writeError(w, http.StatusConflict, "migration already terminal (status="+status+")")
			return
		}
		audit(store, r, AuditMigrationCancel, "migration/"+id, map[string]string{
			"vm":     rec.VMName,
			"phase":  phase,
			"reason": reason,
			"forced": "true",
		}, true, "")
		log.Printf("migration force-fail: id=%s vm=%s phase=%s reason=%q", id, rec.VMName, phase, reason)
		finalizeMigration(store, rec, "failed", reason)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "status": "failed"})
	}
}

// GET /api/vms/screenshot?host=<id>&vm=<name> — proxy the agent's
// screenshot PNG. Exists because the browser renders the kvm-center UI
// over HTTPS (:8190) since v5.0 and can't load a plain-HTTP <img src>
// pointing directly at the agent's :8081 endpoint (mixed-content
// block). Routing the bytes through the server keeps everything on the
// TLS origin while the hypervisor agent stays plain-HTTP on the LAN.
func handleVMScreenshot(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// v5.18.7: screenshot thumbnails are part of the console surface;
		// honour disable_console so an operator who flipped the flag
		// doesn't still leak live VM framebuffers over /api/vms/screenshot.
		if featureBlocked(w, store, "console", "VM console access") {
			return
		}
		hostID := r.URL.Query().Get("host")
		vmName := r.URL.Query().Get("vm")
		if hostID == "" || vmName == "" {
			writeError(w, http.StatusBadRequest, "host and vm query params required")
			return
		}
		agentAddr := store.GetHostAgentAddr(hostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		upstream := fmt.Sprintf("http://%s/screenshot/%s", agentAddr, url.PathEscape(vmName))
		client := store.newAgentClient(hostID, 15*time.Second)
		resp, err := client.Get(upstream)
		if err != nil {
			writeError(w, http.StatusBadGateway, "agent unreachable")
			return
		}
		defer resp.Body.Close()
		// This is served from the origin of the web UI, so nothing but the PNG
		// may come through: a page or a script would act as the user.
		if resp.StatusCode == http.StatusNoContent { // no screenshot now
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			if !json.Valid(body) {
				body, _ = json.Marshal(map[string]string{"error": strings.TrimSpace(string(body))})
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(relayedStatus(resp.StatusCode))
			_, _ = w.Write(body)
			return
		}
		if resp.Header.Get("Content-Type") != "image/png" {
			writeError(w, http.StatusBadGateway, "the agent's answer is not a screenshot")
			return
		}
		for _, h := range []string{"Content-Type", "Content-Length", "Cache-Control", "ETag", "Last-Modified"} {
			if v := resp.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}
		w.WriteHeader(relayedStatus(resp.StatusCode))
		_, _ = io.Copy(w, resp.Body)
	}
}

// GET /api/migrate-status?host=<id> — proxy the agent's migration progress.
func handleMigrateStatus(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hostID := r.URL.Query().Get("host")
		if hostID == "" {
			writeError(w, http.StatusBadRequest, "host query param required")
			return
		}
		agentAddr := store.GetHostAgentAddr(hostID)
		if agentAddr == "" {
			writeError(w, http.StatusNotFound, "host not found")
			return
		}
		client := store.newAgentClient(hostID, 5*time.Second)
		resp, err := client.Get(fmt.Sprintf("http://%s/migrate-status", agentAddr))
		if err != nil {
			writeError(w, http.StatusBadGateway, "agent unreachable")
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(relayedStatus(resp.StatusCode))
		w.Write(body)
	}
}

// GET /health — liveness probe with subsystem depth.
//
// Pre-v5.60.15 this answered HTTP 200 + {"status":"ok"} on every
// request — even when the Mongo backend was unreachable, certs were
// minutes from expiry, or every agent had gone silent. External
// monitors (k8s liveness, uptime checks, Discord ops bot) polling
// /health learned nothing.
//
// v5.60.15 → v5.60.19 contract (post-back-compat fix):
//
//   - HTTP 200 with {"status":"ok"} whenever the server is up and can
//     reach its database.
//   - HTTP 503 with {"status":"down"} when it cannot. What a restart of
//     the server does not repair, such as a hypervisor that is off, does
//     not count here.
//   - The depth signal lives in the new `overall` field
//     (green | amber | red), so a tool that wants per-subsystem
//     state can read it without an extra round-trip.
func handleHealth(store *Store, ca *ClusterCA, reloader *CertReloader, signer *GrantSigner) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, "GET only")
			return
		}
		overall := "green"
		h := getCachedSystemHealth(store, ca, reloader, signer)
		if h != nil && h.Overall != "" {
			overall = h.Overall
		}
		status := http.StatusOK
		bodyStatus := "ok"
		// This is a liveness probe: containers are restarted by it. A
		// hypervisor that is off or an old certificate is no reason for that.
		if h != nil && h.Database.Status == healthStatusRed {
			status = http.StatusServiceUnavailable
			bodyStatus = "down"
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, status, map[string]string{
			"status":  bodyStatus,
			"overall": overall,
			"version": Version,
		})
	}
}

// clientIP extracts the real client IP, honouring X-Forwarded-For.
// telemetryLogState tracks the last log time per host so we don't spam
// the log file once a tick per agent — that scales linearly with fleet
// size and crowds out actual signal. 5 min cadence per host gives
// enough resolution to debug agent connectivity without a flood.
var (
	telemetryLogMu   sync.Mutex
	telemetryLogLast = map[string]time.Time{}
)

const telemetryLogInterval = 5 * time.Minute

func shouldLogTelemetry(hostID string) bool {
	telemetryLogMu.Lock()
	defer telemetryLogMu.Unlock()
	now := time.Now()
	if last, ok := telemetryLogLast[hostID]; ok && now.Sub(last) < telemetryLogInterval {
		return false
	}
	telemetryLogLast[hostID] = now
	return true
}

// trustedProxyCIDRs is the set of CIDRs whose RemoteAddr is allowed
// to set X-Forwarded-For on inbound requests. Populated at process
// start from KVM_CENTER_TRUSTED_PROXIES (comma-separated CIDR list).
// When empty (default), XFF is ignored and clientIP returns
// RemoteAddr only — safe-by-default behaviour for deployments that
// expose kvm-center directly to clients.
var trustedProxyCIDRs []*net.IPNet

func loadTrustedProxies() {
	raw := os.Getenv("KVM_CENTER_TRUSTED_PROXIES")
	if raw == "" {
		return
	}
	out := make([]*net.IPNet, 0, 4)
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		// Allow bare IPs as a /32 (or /128) shorthand.
		if !strings.Contains(p, "/") {
			if strings.Contains(p, ":") {
				p += "/128"
			} else {
				p += "/32"
			}
		}
		_, cidr, err := net.ParseCIDR(p)
		if err != nil {
			log.Printf("KVM_CENTER_TRUSTED_PROXIES: ignoring invalid entry %q: %v", p, err)
			continue
		}
		out = append(out, cidr)
	}
	trustedProxyCIDRs = out
	if len(out) > 0 {
		log.Printf("trusted-proxies: %d CIDR(s) configured — XFF will be honoured for matching peers", len(out))
	}
}

// remoteAddrIP strips the port from RemoteAddr and trims IPv6 brackets.
func remoteAddrIP(remoteAddr string) string {
	ip := remoteAddr
	if idx := strings.LastIndex(ip, ":"); idx != -1 {
		ip = ip[:idx]
	}
	return strings.Trim(ip, "[]")
}

// clientIP returns the real client IP. X-Forwarded-For is honoured
// only when r.RemoteAddr is in the configured KVM_CENTER_TRUSTED_PROXIES
// allowlist; otherwise the header is ignored. This prevents an
// unauthenticated client from spoofing audit-log ActorIP or bypassing
// the per-IP login throttle simply by setting the header themselves.
func clientIP(r *http.Request) string {
	client := remoteAddrIP(r.RemoteAddr)
	// Every proxy appends the address it saw, so only the end of the list is
	// written by proxies we trust; the client may have sent the start itself.
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0 && isTrustedProxy(client); i-- {
		hop := strings.TrimSpace(hops[i])
		if host, _, err := net.SplitHostPort(hop); err == nil {
			hop = host
		}
		ip := net.ParseIP(strings.Trim(hop, "[]"))
		if ip == nil {
			break
		}
		client = ip.String()
	}
	return client
}

func isTrustedProxy(addr string) bool {
	ip := net.ParseIP(addr)
	for _, cidr := range trustedProxyCIDRs {
		if ip != nil && cidr.Contains(ip) {
			return true
		}
	}
	return false
}
