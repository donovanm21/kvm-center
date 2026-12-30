package main

// MIGRATE + OFFLINE_MIGRATE actions — extracted from the
// commander.go switch in v5.38.0 (P2 #1, dispatcher refactor part
// 2). Both handlers write their own responses; dispatcher cases
// reduce to a single call + return.
//
// Pure move; no behaviour change. The post-switch envelope in
// commander.go that turns a (out, err) pair into a respond() is
// inlined here for the MIGRATE path so the move is self-contained.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"kvm-center/internal/models"
)

var hostNameRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// validDestination says whether dest is just an address or a host name. It
// becomes part of a libvirt URI and of ssh's arguments, where other characters
// have a meaning of their own.
func validDestination(dest string) bool {
	return hostNameRe.MatchString(dest) || net.ParseIP(dest) != nil
}

// inURL puts an IPv6 address in brackets. scp needs them too, ssh does not take them.
func inURL(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// handleMigrate runs a synchronous live migration via
// `virsh migrate --live --verbose`. Streams progress frames over
// gRPC for the duration; the SPA reads them off /migrate-status
// for the in-flight progress bar.
func handleMigrate(w http.ResponseWriter, req models.CommandRequest, vmTarget string) {
	handleMigrateWithChecks(w, req, vmTarget, readLiveMigrationState, forwardGrantToDest, runLiveMigrateWithProgress)
}

// Inject only native boundaries for synthetic tests; production always uses the
// bounded state probe and existing grant/migration implementations.
func handleMigrateWithChecks(w http.ResponseWriter, req models.CommandRequest, vmTarget string,
	readState func(context.Context, string) (string, error),
	forwardGrant func(string, string) error,
	migrate func([]string, string, string, string) ([]byte, error),
) {
	dest := req.Params["destination"]
	if !validDestination(dest) {
		respond(w, false, "MIGRATE requires the address of a host in params.destination")
		return
	}
	check := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		state, err := readState(ctx, vmTarget)
		if err != nil || ctx.Err() != nil {
			rejectLiveMigration(w, "Cannot verify source VM state; no live migration started. Retry after the source is available.")
			return false
		}
		if strings.TrimSpace(state) != "running" {
			rejectLiveMigration(w, "Live migration requires a running source VM; no live migration started. Refresh inventory or choose offline migration for a stopped VM.")
			return false
		}
		return true
	}
	if !check() {
		return
	}
	// v5.44.0: operator can flip strict-host-key via Features. Server
	// passes the value through; agent toggles its package-level switch
	// before the SSH-transport paths start ssh.
	setSSHStrict(req.Params["strict_host_key"] == "yes")
	// v5.11: forward the server-minted migration grant to the
	// destination agent so the dest validates + records it before
	// libvirtd's handshake starts. Over SSH its libvirt hook decides:
	// without the hook the migration works without the grant too.
	if grant := req.Params["grant"]; grant != "" {
		if err := forwardGrant(grantAddress(req), grant); err != nil {
			if req.Params["migration_transport"] == "tls" {
				respond(w, false, "destination rejected migration grant: "+err.Error())
				return
			}
			log.Printf("migrate: the grant did not reach the destination: %v", err)
		}
	}
	uri, done, err := migrationURI(dest, req.Params["migration_transport"])
	if err != nil {
		respond(w, false, err.Error())
		return
	}
	defer done()
	if err := checkOldMemoryLive(vmTarget, uri); err != nil {
		respond(w, false, err.Error())
		return
	}
	// --undefinesource removes the source domain definition once the
	// live migration completes. Without it the UI still lists the
	// "ghost" VM on the source host until the next libvirtd restart,
	// surfacing as a duplicate inventory entry (exactly what bit us
	// on the offline path in v5.4.3).
	args := []string{"migrate", "--live", "--persistent", "--undefinesource", "--verbose"}
	encrypted := req.Params["stream_tls"] == "yes"
	if encrypted {
		args = append(args, "--tls")
	}
	copies, shared := false, false
	if req.Params["copy_storage"] == "true" {
		var copyArgs []string
		if copyArgs, shared, err = storageToCopy(vmTarget, uri); err != nil {
			respond(w, false, err.Error())
			return
		}
		copies = len(copyArgs) > 0
		args = append(args, copyArgs...)
	}
	args = append(args, "--", vmTarget, uri)
	// v5.32.9: mark the shared MigrationStatus.Active=true so
	// /self-update + bootstrap.sh --update-agents refuse to restart
	// this agent mid-flight.
	if !check() {
		return
	}
	// The flag is not part of the definition, so libvirt does not take it along.
	autostart, autostartErr := startsWithHost(vmTarget)
	setLiveMigrateActive(req.Params["migration_id"], vmTarget, dest, true)
	out, err := migrate(args, req.Params["migration_id"], vmTarget, dest)
	setLiveMigrateActive(req.Params["migration_id"], vmTarget, dest, false)

	if err != nil {
		msg := liveFailure(out)
		if shared && strings.Contains(msg, unsafeWithoutCopy) {
			msg = "Both hosts use the same files for the VM's disks, but on this host the folder is not network storage, so libvirt does not move the VM while it runs. Migrate it offline."
		}
		log.Printf("command failed: MIGRATE: %v — %s", err, msg)
		respond(w, false, msg)
		return
	}
	// virsh --verbose's combined output is a flood of `Migration:
	// [ N %]` progress lines. Useful for the agent's own log but
	// noisy as a toast in the SPA — collapse to a clean summary.
	// gRPC frames already carried granular progress.
	log.Printf("command ok: MIGRATE vm=%s (virsh progress lines suppressed in response)", vmTarget)
	result := "live migration completed"
	if !encrypted {
		result += "; its memory was sent unencrypted, because a host has no certificate for this yet"
	}
	if autostart {
		_, autostartErr = tlsVirsh(context.Background(), uri)("autostart", vmTarget)
	}
	if autostartErr != nil {
		log.Printf("migrate: autostart of %s: %v", vmTarget, autostartErr)
		result += "; check the VM's autostart setting, it could not be carried over"
	}
	switch {
	case shared && copies:
		result += "; disks on storage that both hosts share were not copied, and the old files of the others are still on the source host"
	case shared:
		result += "; its disks are on storage that both hosts share and were not copied"
	case copies:
		result += "; the old disk files are still on the source host"
	}
	respond(w, true, result)
}

// checkOldMemoryLive is checkOldMemory for a live migration. libvirt accepts a
// destination that has a definition of the same VM that is switched off.
func checkOldMemoryLive(vmTarget, uri string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dst := tlsVirsh(ctx, uri)
	uuid, err := localVirsh("domuuid", vmTarget)
	if err != nil {
		return fmt.Errorf("cannot identify the VM: %w", err)
	}
	known, err := dst("list", "--all", "--uuid")
	if err != nil {
		return fmt.Errorf("cannot list the destination's VMs: %w", err)
	}
	if !slices.ContainsFunc(strings.Fields(known), func(u string) bool { return strings.EqualFold(u, uuid) }) {
		return nil
	}
	return checkOldMemory(uuid, dst)
}

// handleOfflineMigrate kicks the async offline-migrate worker and
// returns immediately. Operator polls /migrate-status.
func handleOfflineMigrate(w http.ResponseWriter, req models.CommandRequest, vmTarget string) {
	handleOfflineMigrateWithStarter(w, req, vmTarget, startOfflineMigrate)
}

func handleOfflineMigrateWithStarter(w http.ResponseWriter, req models.CommandRequest, vmTarget string,
	start func(string, string, string, bool, string, MTLSOptions)) {
	dest := req.Params["destination"]
	if !validDestination(dest) {
		respond(w, false, "OFFLINE_MIGRATE requires the address of a host in params.destination")
		return
	}
	setSSHStrict(req.Params["strict_host_key"] == "yes")
	status := getMigStatus()
	if status.Active {
		respond(w, false, "another migration is already in progress: "+status.VMName)
		return
	}
	keepRaw := req.Params["keep_raw"] == "true"
	// v5.11.4: if the server attached a grant (transport=tls),
	// forward it to the destination so the libvirt hook on dest
	// authorises the eventual VM start.
	opts := MTLSOptions{
		TargetPool:    req.Params["target_pool"],
		NewVMName:     req.Params["new_vm_name"],
		RegenerateMAC: req.Params["regenerate_mac"] == "true",

		DiscardSnapshots: req.Params["discard_snapshots"] == "true",
	}
	if req.Params["migration_transport"] == "tls" {
		// v5.11.4: the server attached a grant, which the destination needs
		// before the VM can start there, and to write out its disks.
		opts.Grant, opts.DestAgent = req.Params["grant"], grantAddress(req)
		if opts.Grant != "" {
			answer, err := prepareGrant(opts.DestAgent, opts.Grant)
			if err != nil {
				respond(w, false, "destination rejected migration grant: "+err.Error())
				return
			}
			opts.DestBoot = answer.BootID
		} else if !keepRaw {
			respond(w, false, "the server gave no permission for this migration: the destination must be an enrolled host")
			return
		}
		if opts.DestBoot == "" && !keepRaw {
			respond(w, false, "the agent on the destination is too old: it cannot confirm that the copied disks are on its storage. Upgrade it, then migrate again")
			return
		}
	}
	log.Printf("command: offline-migrate vm=%s → %s keep_raw=%v transport=%s pool=%q rename=%q regen_mac=%v (async)",
		vmTarget, dest, keepRaw, req.Params["migration_transport"], opts.TargetPool, opts.NewVMName, opts.RegenerateMAC)
	start(vmTarget, dest, req.Params["migration_id"], keepRaw, req.Params["migration_transport"], opts)
	respond(w, true, "offline migration started — poll /migrate-status for progress")
}

// A cancelled/slow probe never falls through to migration. Force the C locale
// for libvirt's state text; retain the existing connection environment.
func readLiveMigrationState(ctx context.Context, target string) (string, error) {
	cmd := exec.CommandContext(ctx, "virsh", "domstate", target)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

var progressLine = regexp.MustCompile(`(?m)^Migration: \[.*\]\s*$`)

// liveFailure is what a failed virsh migrate said, without its progress.
func liveFailure(out []byte) string {
	return explainLiveFailure(strings.TrimSpace(progressLine.ReplaceAllString(string(out), "")))
}

const unsafeWithoutCopy = "Migration without shared storage is unsafe"

var missingPoolPath = regexp.MustCompile(`no storage pool with matching target path '([^']*)'`)

// explainLiveFailure puts what to do before the libvirt errors that users meet
// with a working setup.
func explainLiveFailure(msg string) string {
	if m := missingPoolPath.FindStringSubmatch(msg); m != nil {
		return "The destination has no storage pool for " + m[1] + ". Create one there for this folder, then try again. (" + msg + ")"
	}
	if strings.Contains(msg, unsafeWithoutCopy) {
		return "The VM's disks are on its own host. Turn on copying the storage (copy_storage=true, in kvmctl --copy-storage). (" + msg + ")"
	}
	if strings.Contains(msg, "Hook script execution failed") {
		return "The migration hook of the destination refused the VM: its agent got no permission from the server for this migration. The log of the agent on the source host says why. (" + msg + ")"
	}
	if strings.Contains(msg, "canceled by client") {
		return "Cancelled. The VM stays on its host. (" + msg + ")"
	}
	return msg
}

func rejectLiveMigration(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(models.CommandResponse{Success: false, Message: message})
}
