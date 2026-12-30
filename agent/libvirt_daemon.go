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

	"kvm-center/internal/durable"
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

// agentUnitPath is the unit file that the installer writes.
var agentUnitPath = "/etc/systemd/system/kvm-center-agent.service"

// keepModularLibvirt repairs the unit file of the agent from installers up to
// 5.61.0. It asked for libvirtd on every host, and updates of the agent do not
// change it. Where one daemon per driver is what the host starts by itself, each
// start of the agent then stopped those daemons, with the migration port. That
// has just happened again when this runs, so it is undone as well. VMs keep
// running in between.
func keepModularLibvirt() error {
	unit, err := os.ReadFile(agentUnitPath)
	if err != nil || !strings.Contains(string(unit), "\nWants=libvirtd.service\n") {
		return nil // installed in another way, or right already
	}
	if !anyUnit("is-enabled", "virtqemud.socket") || anyUnit("is-enabled", "libvirtd.service", "libvirtd.socket") {
		return nil
	}
	fixed := strings.ReplaceAll(string(unit), "\nWants=libvirtd.service\n", "\nWants=virtqemud.socket\n")
	fixed = strings.ReplaceAll(fixed, "\nAfter=network.target libvirtd.service\n", "\nAfter=network.target libvirtd.service virtqemud.socket\n")
	tmp := agentUnitPath + ".tmp"
	if err := durable.WriteFile(tmp, []byte(fixed), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, agentUnitPath); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	if modularLibvirt() || !anyUnit("is-active", "libvirtd.service", "libvirtd.socket") {
		return nil
	}
	if err := systemctl("stop", "libvirtd.service", "libvirtd.socket", "libvirtd-ro.socket", "libvirtd-admin.socket", "libvirtd-tls.socket"); err != nil {
		return err
	}
	start := []string{"start"}
	for _, driver := range []string{"qemu", "interface", "network", "nodedev", "nwfilter", "secret", "storage", "proxy"} {
		for _, socket := range []string{".socket", "-ro.socket", "-admin.socket"} {
			if unit := "virt" + driver + "d" + socket; anyUnit("is-enabled", unit) {
				start = append(start, unit)
			}
		}
	}
	if err := systemctl(start...); err != nil {
		return err
	}
	log.Printf("libvirt: the unit file of the agent started libvirtd; repaired, and back to the daemons that this host starts by itself")
	return nil
}

func systemctl(args ...string) error {
	if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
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
		if err := systemctl(args...); err != nil {
			return false, err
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
