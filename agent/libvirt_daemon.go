package main

// libvirt runs either as one daemon (libvirtd) or as one per driver (virtqemud
// and others, with virtproxyd for remote connections). RHEL 9, Rocky Linux 9
// and Fedora start the second kind at boot, also when libvirtd was started by
// hand before, and each kind has its own socket for connections over TLS.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// libvirtServerCertPath exists once this host is enrolled for migrations over mTLS.
var libvirtServerCertPath = "/etc/pki/libvirt/servercert.pem"

const migrationPortTick = time.Minute

// migrationPort is held while the port is opened or closed. RETIRE closes it for good.
var migrationPort struct {
	sync.Mutex
	retired bool
}

// anyUnit asks systemctl "is-active" or "is-enabled", which succeed when it is
// true for one of the units.
func anyUnit(question string, units ...string) bool {
	return exec.Command("systemctl", append([]string{question, "--quiet"}, units...)...).Run() == nil
}

func modularLibvirt() bool {
	return anyUnit("is-active", "virtqemud.socket", "virtqemud.service")
}

// openMigrationPort opens the port for migrations over mTLS when the kind of
// libvirt that runs since the last boot is not the one the installer opened it
// for. An operator who disabled the sockets keeps it closed.
func openMigrationPort() (opened bool, err error) {
	migrationPort.Lock()
	defer migrationPort.Unlock()
	if _, err := os.Stat(libvirtServerCertPath); err != nil || migrationPort.retired {
		return false, nil
	}
	sockets := []string{"libvirtd-tls.socket", "virtproxyd-tls.socket"}
	if anyUnit("is-active", sockets...) || !anyUnit("is-enabled", sockets...) {
		return false, nil
	}
	if !modularLibvirt() {
		return false, errors.New("libvirtd-tls.socket is enabled but not active, so live migrations over mTLS to this host fail; `systemctl stop libvirtd; systemctl start libvirtd-tls.socket libvirtd` opens it (VMs keep running)")
	}
	// A socket cannot be added to a service that runs already. This one only
	// passes connections on, and is started again by the next one.
	for _, args := range [][]string{{"stop", "virtproxyd.service"}, {"start", "virtproxyd.socket", "virtproxyd-tls.socket"}} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return false, fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return true, nil
}

func keepMigrationPort() {
	last := ""
	for {
		msg := ""
		if opened, err := openMigrationPort(); err != nil {
			msg = err.Error()
		} else if opened {
			msg = "opened with virtproxyd-tls.socket, because virtqemud runs here instead of libvirtd"
		}
		if msg != "" && msg != last {
			log.Printf("migration port: %s", msg)
		}
		last = msg
		time.Sleep(migrationPortTick)
	}
}
