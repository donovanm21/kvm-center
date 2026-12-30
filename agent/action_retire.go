package main

// RETIRE action (v5.54.0).
//
// Fired by the kvm-center server when an operator clicks Delete in
// Settings → Hypervisors. The agent acknowledges the command (so the
// server's HTTP call returns cleanly), then in a background goroutine:
//
//   1. disables the TLS socket of libvirt — closes the qemu+tls migration
//      listener, also after the next boot, so peers stop trying to migrate
//      to / from this host;
//   2. removes the boot-order systemd drop-in we installed during
//      enrolment, which would start that socket together with libvirtd;
//   3. removes the migration-grant qemu hook, unless somebody changed it;
//   4. wipes the cert + key + CA bundle under /etc/kvm-center/tls;
//   5. (optionally) removes the agent's files from /opt/kvm-center;
//   6. disables + stops kvm-center-agent.service — which kills the
//      process running this code.
//
// Order matters: step 6 kills the agent, so it must be last AND
// must happen after the HTTP response has flushed. The handler
// responds 200 immediately and schedules the cleanup ~2s later so
// the server sees a clean reply, not a connection-reset midway.
//
// remove_files=false is honoured for operators who want to keep the
// binary + certs around for diagnostics — the agent stops but the
// files stay. Default is full uninstall to match the operator's
// "delete the host" intent.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"kvm-center/internal/models"
)

// handleRetire acks the request, then schedules the cleanup goroutine.
func handleRetire(w http.ResponseWriter, req models.CommandRequest) {
	// Body schema parallels what the server sends in host_retire.go:
	//   { "action":"RETIRE", "params":{"remove_files":"true"|"false"} }
	// Default to full uninstall on missing field.
	removeFiles := true
	if v, ok := req.Params["remove_files"]; ok {
		removeFiles = v != "false" && v != "0"
	}

	// Ack first so the server's HTTP call gets a clean 200 before we
	// stop ourselves. Without this, the server sees an EOF mid-read
	// and can't distinguish "agent retired ok" from "agent crashed".
	respondWithFlagsAndFields(w, true, "retire scheduled", false, map[string]any{
		"remove_files": removeFiles,
	})
	log.Printf("retire: scheduled (remove_files=%v) — agent will stop in ~2s", removeFiles)

	// Run cleanup off the request goroutine so the response flushes.
	go runRetireCleanup(removeFiles)
}

// runRetireCleanup performs the actual teardown. Logs each step and
// keeps going on best-effort even if a single step errors — the
// operator can finish manually if anything sticks.
func runRetireCleanup(removeFiles bool) {
	// Brief pause so the HTTP response actually lands.
	time.Sleep(2 * time.Second)

	steps := []struct {
		desc string
		fn   func() error
	}{
		{"close the migration port", closeMigrationPort},
		{"remove libvirtd-tls boot-order drop-in", func() error {
			return removeIfExists("/etc/systemd/system/libvirtd.service.d/10-kvm-center-tls-socket.conf")
		}},
		{"remove migration-grant qemu hook", func() error {
			return removeMigrationHook("/etc/libvirt/hooks/qemu")
		}},
		{"daemon-reload after drop-in removal", func() error {
			return runOK("systemctl", "daemon-reload")
		}},
	}
	if removeFiles {
		steps = append(steps,
			struct {
				desc string
				fn   func() error
			}{"wipe /etc/kvm-center", func() error {
				return os.RemoveAll("/etc/kvm-center")
			}},
			struct {
				desc string
				fn   func() error
			}{"remove the agent from /opt/kvm-center", func() error {
				return removeAgentFiles("/opt/kvm-center")
			}},
		)
	}
	// disable + stop come last because stopping kills this process.
	steps = append(steps,
		struct {
			desc string
			fn   func() error
		}{"disable kvm-center-agent.service", func() error {
			return runOK("systemctl", "disable", "kvm-center-agent.service")
		}},
		struct {
			desc string
			fn   func() error
		}{"stop kvm-center-agent.service", func() error {
			// systemctl stop blocks until the unit is inactive, which
			// includes signalling our own process. The exec returns
			// only after this process is being killed.
			return runOK("systemctl", "stop", "kvm-center-agent.service")
		}},
	)

	for _, s := range steps {
		if err := s.fn(); err != nil {
			log.Printf("retire: %s: %v (continuing)", s.desc, err)
			continue
		}
		log.Printf("retire: %s ✓", s.desc)
	}
}

// closeMigrationPort disables the TLS sockets of both kinds of libvirt; a host
// may have only one of them.
func closeMigrationPort() error {
	migrationPort.Lock()
	defer migrationPort.Unlock()
	migrationPort.retired = true
	var errs []error
	for _, socket := range []string{"libvirtd-tls.socket", "virtproxyd-tls.socket"} {
		if err := runOK("systemctl", "disable", "--now", socket); err != nil && anyUnit("is-active", socket) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// removeAgentFiles removes what the installer and the updates put into dir. The
// server is installed in the same folder, with the database password in its
// .env file, and a computer can be both.
func removeAgentFiles(dir string) error {
	var errs []error
	for _, pattern := range []string{"kvm-center-agent*", ".kvm-center-agent-new-*", ".agent-update.*", ".migrate-ssh-*"} {
		files, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, file := range files {
			errs = append(errs, os.Remove(file))
		}
	}
	_ = os.Remove(dir) // only when it is empty
	return errors.Join(errs...)
}

// migrationHooks are the SHA-256 sums of scripts/libvirt-hooks-qemu.sh as
// released, with port 8081. Add the new one when the script changes.
var migrationHooks = []string{"41cba00050d7009eb97828df8bf95701b7a231c4ab21403489594e6af1ab8123"}

var hookPort = regexp.MustCompile(`127\.0\.0\.1:\d+`)

// removeMigrationHook removes the hook if it is the one that the installer puts
// there. The installer keeps a hook that was there before, so any other one
// belongs to the owner of the host. A migration check that was merged into it
// does no harm: it accepts everything when no agent answers.
func removeMigrationHook(path string) error {
	hook, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	sum := sha256.Sum256(hookPort.ReplaceAll(hook, []byte("127.0.0.1:8081")))
	if !slices.Contains(migrationHooks, hex.EncodeToString(sum[:])) {
		return errors.New("kept: it is not the hook that KVM Center installs")
	}
	return os.Remove(path)
}

func runOK(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		s := strings.TrimSpace(string(out))
		if s != "" {
			return wrapErr(s, err)
		}
	}
	return err
}

func removeIfExists(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	return os.Remove(path)
}

type wrappedErr struct {
	msg string
	err error
}

func (w wrappedErr) Error() string { return w.msg }
func (w wrappedErr) Unwrap() error { return w.err }

func wrapErr(msg string, err error) error {
	if msg == "" {
		return err
	}
	return wrappedErr{msg: msg, err: err}
}
