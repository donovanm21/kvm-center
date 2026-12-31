package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const migratorKey = "/var/lib/kvm-migrator/.ssh/id_ed25519"
const migratorUser = "kvm-migrator"

// Variables so that tests can use their own folder and need not wait.
var (
	imageDir         = "/var/lib/libvirt/images"
	migrationWorkDir = "/var/tmp" // never memory, unlike /tmp on some hosts
	migrationPoll    = 2 * time.Second
	// migrationStopWait is how long a guest has to shut down before its power is cut.
	migrationStopWait = 2 * time.Minute
)

// MigrationStatus tracks the progress of an in-flight offline migration.
type MigrationStatus struct {
	Active      bool   `json:"active"`
	MigrationID string `json:"migration_id,omitempty"`
	VMName      string `json:"vm_name,omitempty"`
	Dest        string `json:"dest,omitempty"`
	Phase       string `json:"phase"`
	Progress    int    `json:"progress"`
	Detail      string `json:"detail"`
	StartedAt   int64  `json:"started_at,omitempty"`
	Elapsed     int64  `json:"elapsed_s,omitempty"`
	Error       string `json:"error,omitempty"`

	powerCut       string // not empty when the guest had to be stopped by force
	cleanupWarning string // handoff succeeded but the source needs attention
}

var (
	migStatus   MigrationStatus
	migStatusMu sync.RWMutex
	// migCancel cancels the in-flight migration's root context. The
	// offlineMigrate goroutine periodically checks ctx.Err() and routes
	// any non-nil result through the existing rollback() path so the
	// source VM is restored. Set when a migration starts; cleared when
	// it finishes (or is cancelled).
	migCancel context.CancelFunc
	// migReporter pushes progress frames to the server via gRPC so the
	// SPA's progress bar doesn't have to wait on /migrate-status polling.
	// Set on startOfflineMigrate, closed when the goroutine exits. nil
	// when the reporter couldn't open (e.g. server has no gRPC listener
	// yet) — setMigStatus skips silently in that case.
	//
	// INVARIANT: every read and every assignment must happen while
	// holding migStatusMu. Tier S #7 (v5.32.19) locked this down —
	// audit any new caller against the pattern already used by
	// setMigStatus, startOfflineMigrate, and the terminal-flush block.
	migReporter *MigrationProgressReporter
)

// errCancelled is returned from offlineMigrate steps that observed a
// cancelled context; callers route it through rollback().
var errCancelled = errors.New("migration cancelled by operator")

func setMigStatus(phase string, progress int, detail string) {
	migStatusMu.Lock()
	migStatus.Phase = phase
	migStatus.Progress = progress
	migStatus.Detail = detail
	if migStatus.StartedAt > 0 {
		migStatus.Elapsed = time.Now().Unix() - migStatus.StartedAt
	}
	reporter := migReporter
	frame := ProgressFrame{
		MigrationID: migStatus.MigrationID,
		VMName:      migStatus.VMName,
		DestHost:    migStatus.Dest,
		Phase:       phase,
		ProgressPct: int32(progress),
		Detail:      detail,
	}
	migStatusMu.Unlock()
	if reporter != nil && frame.MigrationID != "" {
		// Best-effort; stream errors aren't fatal — HTTP /migrate-status
		// polling still covers correctness, this is just the fast path.
		_ = reporter.Send(frame)
	}
}

// setLiveMigrateActive toggles MigrationStatus.Active for a live
// (synchronous virsh migrate) run so the standard self-update +
// deploy guards refuse to restart the agent mid-flight. v5.29.1's
// guard keyed off this exact flag but only the offline flow set it.
// Called from commander.go's MIGRATE branch wrapping virsh.
func setLiveMigrateActive(migrationID, vmName, dest string, on bool) {
	migStatusMu.Lock()
	defer migStatusMu.Unlock()
	if on {
		// Don't clobber an in-flight offline migration. Offline sets
		// Active=true first; a concurrent MIGRATE would be a server
		// bug but we defend anyway.
		if migStatus.Active && migStatus.Phase != "" {
			return
		}
		migStatus = MigrationStatus{
			Active:      true,
			MigrationID: migrationID,
			VMName:      vmName,
			Dest:        dest,
			Phase:       "live-migrate",
			Progress:    0,
			StartedAt:   time.Now().Unix(),
		}
		return
	}
	// Clearing — only clear if THIS migration owns the slot.
	if migStatus.MigrationID == migrationID || migStatus.VMName == vmName {
		migStatus = MigrationStatus{}
	}
}

func getMigStatus() MigrationStatus {
	migStatusMu.RLock()
	defer migStatusMu.RUnlock()
	s := migStatus
	if s.StartedAt > 0 {
		s.Elapsed = time.Now().Unix() - s.StartedAt
	}
	return s
}

func handleMigrateStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(getMigStatus())
}

// handleCancelMigrate aborts the migration of ?vm=, or the one in flight.
//
// An offline migration observes its cancelled context, breaks out of whatever
// step it is on and rolls back, which restores the source VM. A live one runs
// in virsh and libvirt has to abort it; the VM never stopped running here.
func handleCancelMigrate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	migStatusMu.Lock()
	m, cancel := migStatus, migCancel
	migStatusMu.Unlock()
	vm := r.URL.Query().Get("vm")
	if vm == "" && m.Active {
		vm = m.VMName
	}
	refuse := func(code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
	if vm == "" {
		refuse(http.StatusNotFound, "no migration in flight")
		return
	}

	offline := m.Active && m.VMName == vm && cancel != nil
	if offline {
		if m.Phase == "cleanup" {
			refuse(http.StatusConflict, "too late to cancel: "+vm+" is on "+m.Dest+" already")
			return
		}
		if m.Phase == "rollback" {
			refuse(http.StatusConflict, "the migration has failed or was cancelled already, and is being undone")
			return
		}
		cancel()
	} else {
		ctx, stop := context.WithTimeout(r.Context(), 8*time.Second)
		defer stop()
		ref, err := vmRef(ctx, vm)
		if err != nil {
			refuse(http.StatusConflict, "the migration was not cancelled: "+err.Error())
			return
		}
		if out, err := exec.CommandContext(ctx, "virsh", "domjobabort", "--", ref).CombinedOutput(); err != nil {
			refuse(http.StatusConflict, "the migration was not cancelled: "+cmp.Or(strings.TrimSpace(string(out)), err.Error()))
			return
		}
	}
	log.Printf("cancel-migrate: signalled cancellation for %s (offline=%v)", vm, offline)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"status": "cancelling", "vm": vm, "offline": offline})
}

// MTLSOptions carries v5.11.7 advanced-modal selections through to
// offlineMigrateMTLS. Zero value = previous behaviour (default pool,
// keep VM name, keep original MACs).
type MTLSOptions struct {
	TargetPool    string // destination storage pool; empty = "default"
	NewVMName     string // empty = keep source VM name
	RegenerateMAC bool   // rewrite every <mac/> in domain XML to a fresh random local MAC

	DiscardSnapshots bool // the caller knows that the VM's snapshots are lost

	DestAgent string // address of the agent on the destination
	Grant     string // the server's permission for this migration
	DestBoot  string // the destination's boot ID when it accepted the grant
}

func startOfflineMigrate(vmName, dest, migrationID string, keepRaw bool, transport string, mtlsOptions MTLSOptions) {
	// Reject injection-bearing names before they reach virsh argv or any
	// remote shell string. Surface the rejection through MigrationStatus
	// so the operator sees it on the next /migrate-status poll rather
	// than a silent no-op. Also validate the rename target if one was
	// requested — it becomes a domain name on the destination.
	if err := validVMName(vmName); err != nil {
		migStatusMu.Lock()
		migStatus = MigrationStatus{
			Phase:  "failed",
			VMName: vmName,
			Dest:   dest,
			Error:  err.Error(),
			Detail: "Migration rejected: " + err.Error(),
		}
		migStatusMu.Unlock()
		return
	}
	if mtlsOptions.NewVMName != "" {
		if err := validVMName(mtlsOptions.NewVMName); err != nil {
			migStatusMu.Lock()
			migStatus = MigrationStatus{
				Phase:  "failed",
				VMName: vmName,
				Dest:   dest,
				Error:  err.Error(),
				Detail: "Migration rejected (new VM name): " + err.Error(),
			}
			migStatusMu.Unlock()
			return
		}
	}
	migStatusMu.Lock()
	if migStatus.Active {
		migStatusMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	migCancel = cancel
	migStatus = MigrationStatus{
		Active:      true,
		MigrationID: migrationID,
		VMName:      vmName,
		Dest:        dest,
		Phase:       "starting",
		Progress:    0,
		Detail:      "Initialising offline migration",
		StartedAt:   time.Now().Unix(),
	}
	migStatusMu.Unlock()

	go func() {
		// Open the server-push stream. Best-effort: without it progress still
		// flows via HTTP /migrate-status polling. Not under the lock, and not
		// before the command is answered: it can take long to find out that
		// the server is away.
		if migrationID != "" && telemetryServerURL != "" {
			if grpcAddr := deriveGRPCAddr(telemetryServerURL); grpcAddr != "" {
				rep, err := OpenMigrationProgressReporter(ctx, grpcAddr)
				if err != nil {
					log.Printf("migrate: gRPC progress reporter disabled (%v) — HTTP polling still covers", err)
				} else {
					migStatusMu.Lock()
					migReporter = rep
					migStatusMu.Unlock()
				}
			}
		}
		var err error
		// v5.11.6: mTLS path uses virsh vol-upload over qemu+tls://
		// instead of scp. Falls back to ssh path when transport is
		// anything else or when keep_raw=true (raw conversion on
		// target still needs remote shell; revisit in v5.11.7).
		if transport == "tls" && !keepRaw {
			err = offlineMigrateMTLS(ctx, vmName, dest, mtlsOptions)
		} else {
			err = offlineMigrate(ctx, vmName, dest, keepRaw, mtlsOptions)
		}
		migStatusMu.Lock()
		switch {
		case err == nil:
			migStatus.Phase = "complete"
			migStatus.Progress = 100
			migStatus.Detail = cmp.Or(migStatus.cleanupWarning, "Migration completed successfully")
		case !errors.As(err, &vmLeftOff{}) && (errors.Is(err, errCancelled) || errors.Is(ctx.Err(), context.Canceled)):
			migStatus.Phase = "failed"
			migStatus.Error = "cancelled by operator"
			migStatus.Detail = "Migration cancelled — source VM restored"
		default:
			migStatus.Phase = "failed"
			migStatus.Error = err.Error()
			migStatus.Detail = "Migration failed: " + err.Error()
		}
		if migStatus.powerCut != "" {
			migStatus.Detail += "; " + migStatus.powerCut
		}
		migStatus.Active = false
		if migStatus.StartedAt > 0 {
			migStatus.Elapsed = time.Now().Unix() - migStatus.StartedAt
		}
		migCancel = nil
		reporter, last := migReporter, ProgressFrame{
			MigrationID: migStatus.MigrationID,
			VMName:      migStatus.VMName,
			DestHost:    migStatus.Dest,
			Phase:       migStatus.Phase,
			ProgressPct: int32(migStatus.Progress),
			Detail:      migStatus.Detail,
			Error:       migStatus.Error,
		}
		migReporter = nil
		migStatusMu.Unlock()
		// Send one terminal frame so the SPA sees phase=complete/failed
		// without waiting on the next poll, then close the stream. A server
		// that is away answers neither, so again without the lock.
		if reporter != nil {
			_ = reporter.Send(last)
			_, _, _ = reporter.Close()
		}
	}()
}

// newMigrationDir creates the folder for the copies of the disks that are
// about to be transferred. A copy holds everything the VM's disk holds, so
// only root may enter.
// The agent runs one offline migration at a time: a folder that already exists
// is left over from one that was killed.
func newMigrationDir() (string, error) {
	old, _ := filepath.Glob(migrationWorkDir + "/kvmc-migrate-*")
	for _, dir := range old {
		os.RemoveAll(dir)
	}
	return os.MkdirTemp(migrationWorkDir, "kvmc-migrate-*")
}

const vc = "virsh -c qemu:///system"

// checkCancel returns errCancelled if the operator has cancelled. Cheap
// to call between subprocess steps; keeps the rollback path tidy.
func checkCancel(ctx context.Context) error {
	if ctx.Err() != nil {
		return errCancelled
	}
	return nil
}

func offlineMigrate(ctx context.Context, vmName, dest string, keepRaw bool, opts MTLSOptions) error {
	// Defense in depth: never run the remote-shell interpolation below
	// with an unvalidated name, even if a future caller skips
	// startOfflineMigrate's guard.
	if err := validVMName(vmName); err != nil {
		return err
	}
	dst := sshVirsh(dest)
	if err := checkSSHOptions(opts, dst); err != nil {
		return err
	}
	boot, err := sshOutput(dest, "cat "+bootIDFile)
	if err != nil {
		return fmt.Errorf("cannot reach the destination: %w", err)
	}
	var created []string
	create := func(base, ext string) (string, error) {
		path, err := createRemoteFile(dest, base, ext)
		if err != nil {
			return "", fmt.Errorf("create a disk file on the destination: %w", err)
		}
		created = append(created, path)
		return path, nil
	}
	remove := func(path string) { _, _ = sshMigrator(dest, "rm -f "+shellQuote(path), "") }

	copyTo := func(local, remote string) error {
		args := append([]string{"-i", migratorKey}, sshHostKeyOpts()...)
		out, err := exec.CommandContext(ctx, "scp", append(args, local, fmt.Sprintf("%s@%s:%s", migratorUser, inURL(dest), remote))...).CombinedOutput()
		if err != nil {
			return errors.New(strings.TrimSpace(string(out)))
		}
		return nil
	}

	return offlineMove{
		vmName: vmName, finalName: vmName, discardSnapshots: opts.DiscardSnapshots,
		log:         func(msg string) { log.Printf("offline-migrate %s→%s: %s", vmName, dest, msg) },
		stopTimeout: migrationStopWait,
		dst:         dst, undo: dst,
		// The disk travels as compressed qcow2 in any case. To keep it raw, it is
		// converted back on the destination.
		send: func(d migrationDisk, copyPath string) (migrationDisk, error) {
			base := vmName + "-" + d.Dev
			raw := keepRaw && d.Format == "raw"
			ext := ".qcow2"
			if raw {
				ext = ".transfer"
			}
			remote, err := create(base, ext)
			if err != nil {
				return d, err
			}
			if err := copyTo(copyPath, remote); err != nil {
				return d, fmt.Errorf("transfer failed for %s: %w", d.Dev, err)
			}
			if !raw {
				return migrationDisk{d.Dev, remote, "qcow2"}, nil
			}
			final, err := create(base, ".img")
			if err != nil {
				return d, err
			}
			if _, err := sshOutput(dest, fmt.Sprintf("qemu-img convert -f qcow2 -O raw %s %s", shellQuote(remote), shellQuote(final))); err != nil {
				return d, fmt.Errorf("raw conversion on the destination failed for %s: %w", d.Dev, err)
			}
			remove(remote)
			return migrationDisk{d.Dev, final, "raw"}, nil
		},
		sendNVRAM: func(path string) (string, error) {
			remote, err := create(vmName+"-nvram", ".fd")
			if err != nil {
				return "", err
			}
			return remote, copyTo(path, remote)
		},
		discard: func() {
			for _, path := range created {
				remove(path)
			}
		},
		edit: func(definition string) string { return definition },
		define: func(definition string) error {
			_, _ = sshMigrator(dest, "for f in /etc/qemu-kvm/bridge.conf /etc/qemu/bridge.conf; do [ -d $(dirname $f) ] && grep -q 'allow br0' $f 2>/dev/null || echo 'allow br0' >> $f; done", "")
			// sshd may hand over a socket, which cannot be opened again as /dev/stdin.
			if out, err := sshMigrator(dest, "cat | "+vc+" define /dev/stdin", definition); err != nil {
				return errors.New(out)
			}
			return nil
		},
		sync: func(paths []string) error { return sshSync(dest, boot, paths) },
	}.run(ctx)
}

// checkSSHOptions refuses what this path cannot do, instead of ignoring it.
func checkSSHOptions(opts MTLSOptions, dst virshFunc) error {
	if opts.NewVMName != "" || opts.RegenerateMAC {
		return errors.New("renaming the VM and new MAC addresses need the mTLS transport and conversion to qcow2")
	}
	if opts.TargetPool == "" {
		return nil
	}
	pool, err := dst("pool-dumpxml", opts.TargetPool)
	if err != nil {
		return fmt.Errorf("cannot read storage pool %s on the destination: %w", opts.TargetPool, err)
	}
	if path := extractPoolPath(pool); filepath.Clean(path) != imageDir {
		return fmt.Errorf("this migration can only write to %s; storage pool %s needs the mTLS transport and conversion to qcow2", imageDir, opts.TargetPool)
	}
	return nil
}

// shellQuote wraps s in single quotes with any embedded quote
// escaped. Used when composing remote shell commands built from
// server-supplied paths so an operator-controlled disk name can't
// break out of the argument.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func sshCommand(host, cmd string) *exec.Cmd {
	args := append([]string{"-i", migratorKey}, sshHostKeyOpts()...)
	return exec.Command("ssh", append(args, migratorUser+"@"+host, cmd)...)
}

func sshMigrator(host, cmd, stdin string) (string, error) {
	c := sshCommand(host, cmd)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	out, err := c.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
