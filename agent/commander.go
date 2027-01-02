package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"kvm-center/internal/models"
	"kvm-center/internal/novnc"
)

// runLiveMigrateWithProgress wraps `virsh migrate --verbose` and streams
// progress to the server over the existing StreamMigrationProgress
// gRPC handler. Parses "Migration: [ N %]" lines on stderr as they
// arrive — virsh emits them every ~1 s while dirty pages are being
// copied. Returns the combined stdout+stderr + exit error just like
// exec.CombinedOutput() so the caller's terminal-state logic is
// unchanged. If migration_id is empty (e.g. tests or legacy callers)
// or the server has no gRPC listener, progress streaming is skipped
// silently and only the terminal HTTP response carries the outcome.
func runLiveMigrateWithProgress(args []string, migrationID, vmName, dest string) ([]byte, error) {
	cmd := exec.Command("virsh", args...)
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	// Optional progress reporter. Best-effort; failure to open means
	// the server will still get the terminal HTTP response at the end.
	var rep *MigrationProgressReporter
	if migrationID != "" && telemetryServerURL != "" {
		if grpcAddr := deriveGRPCAddr(telemetryServerURL); grpcAddr != "" {
			if r, err := OpenMigrationProgressReporter(context.Background(), grpcAddr); err == nil {
				rep = r
			} else {
				log.Printf("live-migrate: gRPC progress reporter disabled (%v)", err)
			}
		}
	}

	var mu sync.Mutex
	var combined []byte
	collect := func(r io.Reader, isStderr bool) {
		scanner := newMigrateProgressScanner(r)
		for scanner.Scan() {
			line := scanner.Text()
			mu.Lock()
			combined = append(combined, line...)
			combined = append(combined, '\n')
			mu.Unlock()
			if !isStderr || rep == nil {
				continue
			}
			if pct, ok := parseMigrationProgress(line); ok {
				_ = rep.Send(ProgressFrame{
					MigrationID: migrationID,
					VMName:      vmName,
					DestHost:    dest,
					Phase:       "transfer",
					ProgressPct: int32(pct),
					Detail:      line,
				})
			}
		}
	}

	done := make(chan struct{}, 2)
	go func() { collect(stdout, false); done <- struct{}{} }()
	go func() { collect(stderr, true); done <- struct{}{} }()
	<-done
	<-done
	err := cmd.Wait()

	if rep != nil {
		// Flush a terminal frame so the SPA sees 100%/failed without
		// waiting on the next /migrate-status poll, then close.
		phase := "complete"
		pct := int32(100)
		errMsg := ""
		if err != nil {
			phase = "failed"
			pct = 0
			errMsg = cmp.Or(liveFailure(combined), err.Error())
		}
		_ = rep.Send(ProgressFrame{
			MigrationID: migrationID,
			VMName:      vmName,
			DestHost:    dest,
			Phase:       phase,
			ProgressPct: pct,
			Error:       errMsg,
		})
		_, _, _ = rep.Close()
	}
	return combined, err
}

// migrateProgressRe captures the integer part of virsh --verbose's
// migration progress ticks. The fractional tail is optional because
// virsh emits decimals ("Migration: [ 0.08 %]", "[100.00 %]").
var migrateProgressRe = regexp.MustCompile(`Migration:\s*\[\s*(\d+)(?:\.\d+)?\s*%\]`)

// parseMigrationProgress returns the integer percentage carried by a
// virsh "Migration: [N %]" line. Second return is false if the line
// isn't a progress tick or the captured integer falls outside the
// 0-100 % envelope (Tier 2 #7, v5.37.0). Pre-fix the value was
// passed through unchecked — a malformed input could push >100 into
// the SPA's progress bar geometry.
func parseMigrationProgress(line string) (int, bool) {
	m := migrateProgressRe.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	pct, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	if pct < 0 || pct > 100 {
		return 0, false
	}
	return pct, true
}

// newMigrateProgressScanner wraps bufio.Scanner with a split function
// that yields on either \n or \r. virsh --verbose separates progress
// ticks with \r so they overwrite the same terminal line; the default
// splitter would buffer every tick until the process exited.
func newMigrateProgressScanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64*1024), 1024*1024)
	s.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if atEOF && len(data) == 0 {
			return 0, nil, nil
		}
		if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	return s
}

// powerCycleWait and powerCyclePoll are how long a guest has to shut down
// before its power is cut, and how often that is looked at.
var powerCycleWait, powerCyclePoll = time.Minute, 2 * time.Second

// cutPower ends a VM whose guest did not shut down when asked. It reports
// whether that was necessary: the guest may have finished at the last moment.
func cutPower(vmTarget string) (cut bool, err error) {
	_, err = localVirsh("destroy", vmTarget)
	if state, _ := localVirsh("domstate", vmTarget); state != "shut off" {
		return false, fmt.Errorf("the VM could not be stopped: %v", err)
	}
	return err == nil, nil
}

// powerCutNote tells the operator what they cannot see otherwise: data that
// the guest had not written to its disk is lost.
func powerCutNote(waited time.Duration) string {
	return fmt.Sprintf("the guest did not shut down within %d seconds, so its power was cut", int(waited.Seconds()))
}

// shutDownVM shuts the VM down, by force when the guest does not react, and
// says so in note. EDIT_VM with allow_shutdown=true changes the definition
// after it and starts the VM itself.
func shutDownVM(vmTarget string) (note string, err error) {
	_, _ = localVirsh("shutdown", vmTarget)
	for start := time.Now(); time.Since(start) < powerCycleWait; {
		time.Sleep(powerCyclePoll)
		if state, _ := localVirsh("domstate", vmTarget); state == "shut off" {
			return "", nil
		}
	}
	cut, err := cutPower(vmTarget)
	if cut {
		note = powerCutNote(powerCycleWait)
		log.Printf("%s: %s", vmTarget, note)
	}
	return note, err
}

// dropSavedMemory deletes the memory of a VM that was saved (virsh managedsave,
// or libvirt-guests when the host restarted) before it was reverted. libvirt
// keeps it, and would load it at the next start on top of the older disks: the
// guest then writes what it remembers of the newer ones and destroys them.
func dropSavedMemory(vmTarget string) error {
	if _, err := localVirsh("managedsave-remove", vmTarget); err != nil {
		return fmt.Errorf("the snapshot was restored, but the memory that libvirt saved of this VM before could not be deleted: %w. Do not start the VM before `virsh managedsave-remove` works; the old memory would damage its disks", err)
	}
	return nil
}

// savedMemoryNote is added to the answer about a changed definition. A saved VM
// goes on with the hardware it had when it was saved.
func savedMemoryNote(vmTarget string) string {
	if saved, _ := domInfo(vmTarget, "Managed save:"); saved != "yes" {
		return ""
	}
	return "; the VM is saved, not shut down: its next start continues it with the old hardware, and the change applies after it was shut down once"
}

// resumeWait is how long a resumed guest has to run into the same error again.
var resumeWait = 2 * time.Second

// pauseReason says why a VM is paused that START may continue, or "". libvirt
// pauses a VM when a write to its disk fails, mostly because the storage is
// full. A VM that is paused for a migration, a dump or a save is not ours.
func pauseReason(vmTarget string) string {
	state, _ := localVirsh("domstate", vmTarget, "--reason")
	reason, _ := strings.CutPrefix(state, "paused (")
	switch reason = strings.TrimSuffix(reason, ")"); reason {
	case "user", "I/O error", "watchdog", "from snapshot":
		return reason
	}
	return ""
}

// resumeVM continues a paused VM. A guest whose disk still cannot be written is
// paused again at once, which virsh does not report.
func resumeVM(ctx context.Context, req models.CommandRequest, vmTarget, reason string) ([]byte, error) {
	out, err := runWithWatchdog(ctx, req, "START", "virsh", "resume", vmTarget)
	if err != nil || reason != "I/O error" {
		return out, err
	}
	time.Sleep(resumeWait)
	if pauseReason(vmTarget) == reason {
		err = errors.New("the VM was paused again at once: a write to its disk still fails. Is there free space in its storage pool?")
		return []byte(err.Error()), err
	}
	return out, nil
}

// powerCycleVM shuts the VM down and starts it, so that qemu is spawned again
// and picks up --config-only EDIT_VM changes (memory cap, vCPU max, etc).
// Returns the output of the start command for the answer.
func powerCycleVM(vmTarget string) ([]byte, error) {
	note := ""
	if state, _ := localVirsh("domstate", vmTarget); state != "shut off" {
		var err error
		if note, err = shutDownVM(vmTarget); err != nil {
			return []byte(err.Error()), err
		}
	}
	out, err := exec.Command("virsh", "start", vmTarget).CombinedOutput()
	if note != "" {
		out = append(bytes.TrimSpace(out), "; "+note...)
	}
	return out, err
}

// agentCommandPort is set by main() so on-demand telemetry refresh
// calls can stamp the right agent_port on the payload. 0 when unset
// (test or pre-boot).
var agentCommandPort int

// handleRefreshTelemetry runs one telemetry collection + send cycle
// on demand and waits for it to complete. Used by the server's
// virsh-reconcile admin endpoint so the caller can read the store
// immediately after and see the up-to-date state. Tier S #1,
// v5.32.21.
func handleRefreshTelemetry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if telemetryServerURL == "" {
		http.Error(w, "agent has no server URL configured", http.StatusPreconditionFailed)
		return
	}
	if err := sendTelemetry(telemetryServerURL, agentCommandPort); err != nil {
		http.Error(w, "telemetry was not accepted: "+err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true,"refreshed":true}`))
}

// StartCommandServer listens for POST /command from the control plane.
// currentMaxMemKiB returns the persisted <memory> cap for vmTarget
// in KiB. Used by EDIT_VM's mem_mb path to decide setmem/setmaxmem
// ordering when crossing the current cap. Returns 0 on any failure.
func currentMaxMemKiB(vmTarget string) int64 {
	out, err := exec.Command("virsh", "dumpxml", "--inactive", vmTarget).Output()
	if err != nil {
		return 0
	}
	// Grep first `<memory unit='KiB'>N</memory>` block.
	s := string(out)
	i := strings.Index(s, "<memory")
	if i < 0 {
		return 0
	}
	j := strings.Index(s[i:], ">")
	if j < 0 {
		return 0
	}
	k := strings.Index(s[i+j:], "</memory>")
	if k < 0 {
		return 0
	}
	raw := strings.TrimSpace(s[i+j+1 : i+j+k])
	n, _ := strconv.ParseInt(raw, 10, 64)
	return n
}

// selfUpdateServerURL + selfUpdateBinaryPath are set by the caller
// so the /self-update handler knows where to pull the new binary
// from and where its own executable lives on disk. Wired in
// agent/main.go's StartCommandServer call site.
var (
	selfUpdateServerURL  string
	selfUpdateBinaryPath string
)

// SetSelfUpdateConfig seeds the /self-update endpoint's dependencies.
// Called from main() after the server URL + binary path are resolved.
func SetSelfUpdateConfig(serverURL, binaryPath string) {
	selfUpdateServerURL = serverURL
	selfUpdateBinaryPath = binaryPath
}

func StartCommandServer(addr string) {
	log.Printf("agent command server listening on %s", addr)
	if err := commandServer(addr).ListenAndServe(); err != nil {
		// Bail loud — without the command server the agent can still
		// post telemetry but not accept any operator commands, which
		// will manifest as silent timeouts in the WebUI. Better to
		// crash so systemd restarts and surfaces the issue.
		log.Fatalf("commander: listen %s failed (port already in use?): %v", addr, err)
	}
}

// commandServer has no limit for whole requests: uploads and migrations take long.
func commandServer(addr string) *http.Server {
	return &http.Server{Addr: addr, Handler: commandMux(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 3 * time.Minute}
}

func commandMux() *http.ServeMux {
	mux := http.NewServeMux()
	// Server-initiated routes require a valid command-auth signature (C1)
	// once the server advertises that it signs (see command_auth.go).
	// /health and routes with their own auth or non-server callers
	// (/console + /ws use console tokens; /prepare-grant, /sync-vm + /grant-active
	// are called by the libvirt qemu hook and peer agents) are
	// intentionally left unwrapped.
	mux.HandleFunc("/command", requireCommandAuth(handleCommand))
	// v5.47.2: read-only lookup for the server's reconciler. When the
	// initial POST /command response is lost (transport error /
	// timeout / 5xx), the server polls this endpoint to recover the
	// actual outcome from the agent's outcome cache.
	mux.HandleFunc("/command-outcome", requireCommandAuth(handleCommandOutcome))
	// v5.48 (PR-2f): operator-driven cancellation. POST with
	// ?request_id=<id> + optional `{"reason":"..."}` body. SIGTERM
	// child, 5 s grace, SIGKILL. For MIGRATE/OFFLINE_MIGRATE we
	// also call `virsh domjobabort` so libvirtd can wind its state
	// machine down cleanly. Idempotent — already-terminal rows
	// return their existing state.
	mux.HandleFunc("/command/cancel", requireCommandAuth(handleCancelCommand))
	mux.HandleFunc("/console/", handleConsolePage)
	mux.Handle(novnc.Path, novnc.Handler())
	mux.HandleFunc("/ws/", handleConsoleWS)
	mux.HandleFunc("/screenshot/", requireCommandAuth(handleVMScreenshot))
	mux.HandleFunc("/snapshots/", requireCommandAuth(handleSnapshotList))
	mux.HandleFunc("/migrate-status", requireCommandAuthOrLocal(handleMigrateStatus))
	// v5.11: destination-side endpoint that validates + caches an
	// incoming migration grant right before libvirtd handshakes with
	// the source over qemu+tls.
	mux.HandleFunc("/prepare-grant", handlePrepareGrant)
	mux.HandleFunc("/sync-vm", handleSyncVM)
	// v5.11.1: consulted by /etc/libvirt/hooks/qemu to enforce that a
	// migration the dest is about to accept was actually authorised.
	mux.HandleFunc("/grant-active", handleGrantActive)
	mux.HandleFunc("/cancel-migrate", requireCommandAuth(handleCancelMigrate))
	mux.HandleFunc("/self-update", requireCommandAuth(handleSelfUpdate))
	mux.HandleFunc("/storage-browse", requireCommandAuth(handleStorageBrowse))
	mux.HandleFunc("/storage-upload", requireCommandAuth(asWork("an upload", handleStorageUpload)))
	mux.HandleFunc("/storage-file", requireCommandAuth(handleStorageDelete))
	mux.HandleFunc("/vm-create-info", requireCommandAuth(handleVMCreateInfo))
	mux.HandleFunc("/vm-create", requireCommandAuth(asWork("the creation of a VM", handleVMCreate)))
	// v5.58.0 — storage-pool lifecycle. Matching server routes are
	// under /api/hosts/<id>/storage/pools/...
	mux.HandleFunc("/pool-define", requireCommandAuth(handlePoolDefine))
	mux.HandleFunc("/pool/", requireCommandAuth(func(w http.ResponseWriter, r *http.Request) {
		// Path shapes:
		//   POST /pool/<name>/<action>     → handlePoolAction
		//   DELETE /pool/<name>            → handlePoolDelete
		rest := strings.TrimPrefix(r.URL.Path, "/pool/")
		rest = strings.TrimSuffix(rest, "/")
		if r.Method == http.MethodDelete && !strings.Contains(rest, "/") {
			handlePoolDelete(w, r)
			return
		}
		handlePoolAction(w, r)
	}))
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})
	// v5.32.21, Tier S #1: on-demand telemetry refresh. Admin hits
	// /api/admin/reconcile/{host} on the server, server proxies to
	// this endpoint, agent collects + POSTs telemetry synchronously.
	// Returns after the telemetry call completes so the caller can
	// diff before/after.
	mux.HandleFunc("/refresh-telemetry", requireCommandAuth(handleRefreshTelemetry))
	return mux
}

func handleCommand(w http.ResponseWriter, r *http.Request) {
	handleCommandWithResolver(w, r, runCommandBody, resolveNativeCommandTarget)
}

func handleCommandWithExecutor(w http.ResponseWriter, r *http.Request, execute func(http.ResponseWriter, models.CommandRequest)) {
	handleCommandWithResolver(w, r, execute, func(req models.CommandRequest) (models.CommandRequest, error) { return req, nil })
}
func handleCommandWithResolver(w http.ResponseWriter, r *http.Request, execute func(http.ResponseWriter, models.CommandRequest), resolve func(models.CommandRequest) (models.CommandRequest, error)) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}

	var req models.CommandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respond(w, false, "invalid JSON: "+err.Error())
		return
	}

	if ops == nil {
		http.Error(w, "durable command store unavailable", http.StatusServiceUnavailable)
		return
	}
	if req.RequestID == "" {
		// Legacy calls still execute, but every owner participates in the
		// durable target fence. Clients must reuse this returned ID to retry.
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			http.Error(w, "request ID unavailable", http.StatusServiceUnavailable)
			return
		}
		req.RequestID = "legacy-" + hex.EncodeToString(id[:])
	}
	w.Header().Set("X-Request-Id", req.RequestID)
	replay, running, err := claimCommand(req)
	if err != nil {
		log.Printf("command: cannot claim req_id=%s: %v", req.RequestID, err)
		if errors.Is(err, errNotStarted) || neverAdmitted(req.RequestID) {
			// Without this the server would wait for an outcome that never comes,
			// and refuse other commands for the VM until then.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(models.CommandResponse{Message: claimRefusal(err)})
			return
		}
		http.Error(w, "command state unavailable; retry with the same request_id", http.StatusServiceUnavailable)
		return
	}
	if replay != nil {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Command-Replayed", "true")
		w.WriteHeader(replay.status)
		_, _ = w.Write(replay.body)
		return
	}
	if running {
		respondAccepted(w, req.RequestID)
		return
	}
	boundExecute := func(w http.ResponseWriter, submitted models.CommandRequest) {
		resolved, err := resolve(submitted)
		if err != nil {
			http.Error(w, "target binding failed: "+err.Error(), http.StatusConflict)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), opsLookupDeadline)
		err = ops.bindResolved(ctx, submitted, resolved)
		cancel()
		if err != nil {
			http.Error(w, "resolved target admission failed", http.StatusServiceUnavailable)
			return
		}
		execute(w, resolved)
	}
	if asyncEnabled() && asyncEligibleAction(req.Action) {
		respondAccepted(w, req.RequestID)
		go runCommandBodyAsyncWithExecutor(req, boundExecute)
		return
	}
	// Buffer both paths so a panic after a partial response cannot be
	// cached as success or sent with an already-committed success status.
	cap := executeClaimedCommand(req, boundExecute)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(cap.status)
	_, _ = w.Write(cap.body)
}

// runCommandBody is the action dispatcher — vmTarget validation +
// the per-action switch. Extracted so the async path (PR-2e) can
// drive it from a goroutine against a captureResponseWriter.
func runCommandBody(w http.ResponseWriter, req models.CommandRequest) {
	// Host-level actions are dispatched before the vmTarget check
	// because they don't operate on a single VM.
	if strings.ToUpper(req.Action) == "RETIRE" {
		handleRetire(w, req)
		return
	}

	if strings.ToUpper(req.Action) == "CLOSE_VM_COMMANDS" {
		ctx, cancel := context.WithTimeout(context.Background(), opsLookupDeadline)
		defer cancel()
		if ops == nil {
			respond(w, false, "durable command store unavailable")
			return
		}
		if err := ops.closeTarget(ctx, req); err != nil {
			respond(w, false, err.Error())
			return
		}
		respond(w, true, "Target command admission permanently closed; query dispatch evidence and independently verify native state before cleanup")
		return
	}
	vmTarget := commandExecutionTarget(req)
	if vmTarget == "" {
		respond(w, false, "vm_name or vm_uuid required")
		return
	}

	log.Printf("command: action=%s vm=%s", req.Action, vmTarget)

	// The migration depends on the VM staying as it is. An offline one ends
	// with the removal of the VM and its disks from this host.
	if m := getMigStatus(); m.Active && (m.VMName == vmTarget || m.VMName == req.VMName) {
		respond(w, false, m.VMName+" is being migrated to "+m.Dest+"; wait for the end of the migration or cancel it")
		return
	}

	var (
		out []byte
		err error
	)

	bgCtx := context.Background()
	switch strings.ToUpper(req.Action) {
	case "START":
		if reason := pauseReason(vmTarget); reason != "" {
			out, err = resumeVM(bgCtx, req, vmTarget, reason)
			break
		}
		out, err = runWithWatchdog(bgCtx, req, "START", "virsh", "start", vmTarget)
	case "STOP":
		// Prefer graceful shutdown; fall back to destroy after 30s (handled by the caller).
		out, err = runWithWatchdog(bgCtx, req, "STOP", "virsh", "shutdown", vmTarget)
	case "FORCESTOP":
		out, err = runWithWatchdog(bgCtx, req, "FORCESTOP", "virsh", "destroy", vmTarget)
	case "RESTART":
		out, err = runWithWatchdog(bgCtx, req, "RESTART", "virsh", "reboot", vmTarget)
	case "POWER_CYCLE":
		// v5.30.0: full power-cycle — shutdown + wait + start. Unlike
		// `virsh reboot` (RESTART) this actually re-spawns qemu so
		// EDIT_VM config changes like the memory cap and vCPU max take
		// effect. RESTART maps to an in-guest ACPI reboot which keeps
		// the same qemu process, so setmaxmem/--config never applied.
		// Watchdog applies to the whole sequence (shutdown + wait + start).
		out, err = powerCycleVM(vmTarget)
	case "SNAPSHOT":
		snapName := req.Params["name"]
		if snapName == "" {
			snapName = fmt.Sprintf("snap-%d", timeNow())
		}
		// Without "--", virsh reads a name that starts with "--" as an option.
		out, err = runWithWatchdog(bgCtx, req, "SNAPSHOT", "virsh", "snapshot-create-as", "--", vmTarget, snapName)
	case "REVERT_SNAPSHOT":
		snapName := req.Params["name"]
		if snapName == "" {
			respond(w, false, "REVERT_SNAPSHOT requires params.name")
			return
		}
		out, err = runWithWatchdog(bgCtx, req, "REVERT_SNAPSHOT", "virsh", "snapshot-revert", "--force", "--", vmTarget, snapName)
		if err == nil {
			if err = dropSavedMemory(vmTarget); err != nil {
				out = []byte(err.Error())
			}
		}
	case "EDIT_VM":
		handleEditVM(w, req, vmTarget)
		return
	case "CHANGE_MEDIA":
		handleChangeMedia(w, req, vmTarget)
		return
	case "DELETE_SNAPSHOT":
		handleDeleteSnapshot(w, req, vmTarget)
		return
	case "MIGRATE":
		handleMigrate(w, req, vmTarget)
		return
	case "DELETE_VM":
		handleDeleteVM(w, req, vmTarget)
		return
	case "OFFLINE_MIGRATE":
		handleOfflineMigrate(w, req, vmTarget)
		return
	default:
		respond(w, false, "unknown action: "+req.Action)
		return
	}

	msg := strings.TrimSpace(string(out))
	if err != nil {
		log.Printf("command failed: %s: %v — %s", req.Action, err, msg)
		respond(w, false, failureReason(err, msg))
		return
	}
	// For live MIGRATE the combined output is a flood of `Migration:
	// [ N %]` progress lines from virsh --verbose. Useful for the log
	// but noisy as a toast/SPA response — collapse to a clean summary.
	// The already-streamed gRPC frames carry the granular progress.
	if strings.ToUpper(req.Action) == "MIGRATE" {
		log.Printf("command ok: MIGRATE vm=%s (virsh progress lines suppressed in response)", vmTarget)
		respond(w, true, "live migration completed")
		return
	}
	log.Printf("command ok: %s vm=%s: %s", req.Action, vmTarget, msg)
	respond(w, true, msg)
}

// failureReason is what the user reads about a failed command: normally what
// virsh printed. A virsh that was ended at the time limit printed nothing, and
// libvirt goes on with what it was asked to do.
func failureReason(err error, printed string) string {
	if errors.Is(err, ErrWatchdog) {
		printed = strings.TrimSpace(err.Error() + ". " + printed)
		return printed + " libvirt may still finish it: check the VM before you try again."
	}
	return cmp.Or(printed, err.Error())
}

// handleCommandOutcome is the read-only lookup the server's
// reconciler hits when its POST /command call timed out or got a
// 5xx. We answer from the in-memory outcome cache (10 m TTL pre-
// 5.47.2; bumped to 35 m in this release so the cache always
// outlives the server's 30 m reconcile window).
//
// 200 → cached outcome; 404 → request_id not in cache (either it
// never reached us, the agent restarted, or the cache window passed
// — the server's reconciler keeps the entry pending until its own
// deadline expires, then transitions to "unknown").
//
// Note: this endpoint is mounted on the existing :8081 mux and so
// inherits whatever auth posture that mux has. The mux is bound to
// the management LAN today; once the gRPC mTLS rollout completes
// (Tier A2 in the v5.47 roadmap proposals), this endpoint inherits
// the same authn/authz.
func handleCommandOutcome(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("request_id")
	if id == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "missing request_id"})
		return
	}
	status, body, cachedAt, ok := outcomes.lookup(id)
	if !ok && ops != nil {
		ctx, cancel := context.WithTimeout(r.Context(), opsLookupDeadline)
		evidence, err := ops.dispatchEvidence(ctx, id)
		cancel()
		if err == nil {
			outcome := "unknown"
			lookupCtx, stop := context.WithTimeout(r.Context(), opsLookupDeadline)
			if op, readErr := ops.Get(lookupCtx, id); readErr == nil && op != nil && (op.State == OpStateRunning || op.State == OpStatePending) {
				outcome = "running"
			}
			stop()
			raw, _ := json.Marshal(evidence)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(models.CommandOutcomeResponse{RequestID: id, Outcome: outcome, Message: "Retained dispatch evidence is separate from logical outcome", Dispatch: raw})
			return
		}
	}
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":      "unknown request_id",
			"request_id": id,
		})
		return
	}
	resp := models.CommandOutcomeResponse{
		RequestID:  id,
		StatusCode: status,
		CachedAt:   cachedAt,
	}
	if ops != nil {
		ctx, cancel := context.WithTimeout(r.Context(), opsLookupDeadline)
		if evidence, err := ops.dispatchEvidence(ctx, id); err == nil {
			resp.Dispatch, _ = json.Marshal(evidence)
		}
		cancel()
	}
	switch {
	case status >= 200 && status < 300:
		resp.Outcome = "success"
	case status >= 400:
		resp.Outcome = "failed"
	default:
		resp.Outcome = "unknown"
	}
	// Best-effort: extract Message from the cached body so the
	// reconciler doesn't have to re-parse the agent's response shape.
	var parsed struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	resp.Message = parsed.Message
	if resp.Outcome == "unknown" {
		resp.Message = cmp.Or(parsed.Error, parsed.Message)
	}
	if resp.Outcome == "failed" {
		if parsed.Error != "" {
			resp.Error = parsed.Error
		} else if parsed.Message != "" {
			resp.Error = parsed.Message
		} else {
			resp.Error = strings.TrimSpace(string(body))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func respond(w http.ResponseWriter, success bool, message string) {
	respondWithFlags(w, success, message, false)
}

// respondWithFlags is the fuller variant that can carry the
// RequiresReboot signal. EDIT_VM uses this when live-apply fails but
// --config worked: the SPA surfaces a shutdown + reboot prompt so
// the operator doesn't stare at a "success" toast while wondering
// why nothing changed.
func respondWithFlags(w http.ResponseWriter, success bool, message string, requiresReboot bool) {
	respondWithFlagsAndFields(w, success, message, requiresReboot, nil)
}

// respondWithFlagsAndFields adds the UpdatedFields map for commands
// that want the server to refresh its cached VM record immediately.
func respondWithFlagsAndFields(w http.ResponseWriter, success bool, message string, requiresReboot bool, updated map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	if !success {
		w.WriteHeader(http.StatusInternalServerError)
	}
	json.NewEncoder(w).Encode(models.CommandResponse{
		Success:        success,
		Message:        message,
		RequiresReboot: requiresReboot,
		UpdatedFields:  updated,
	})
}

func timeNow() int64 {
	return time.Now().Unix()
}
