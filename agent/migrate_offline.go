package main

// Steps of an offline migration that do not depend on how it reaches the
// destination. migrate_mtls.go talks to the destination's libvirt directly,
// migrate.go goes through SSH.

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// virshFunc runs one virsh command on a host and returns its standard output.
type virshFunc func(args ...string) (string, error)

func localVirsh(args ...string) (string, error) {
	return outputOf(exec.Command("virsh", args...))
}

func tlsVirsh(ctx context.Context, uri string) virshFunc {
	return func(args ...string) (string, error) {
		return outputOf(exec.CommandContext(ctx, "virsh", append([]string{"-c", uri}, args...)...))
	}
}

func sshVirsh(dest string) virshFunc {
	return func(args ...string) (string, error) {
		cmd := "LC_ALL=C " + vc
		for _, a := range args {
			cmd += " " + shellQuote(a)
		}
		return sshOutput(dest, cmd)
	}
}

// sshOutput is sshMigrator without ssh's own messages in the result.
func sshOutput(dest, cmd string) (string, error) {
	return outputOf(sshCommand(dest, cmd))
}

func outputOf(cmd *exec.Cmd) (string, error) {
	cmd.Env = append(os.Environ(), "LC_ALL=C") // state names are translated otherwise
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		err = errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	return strings.TrimSpace(string(out)), err
}

type migrationDisk struct{ Dev, Path, Format string }

type domainDisk struct {
	Type   string `xml:"type,attr"`
	Device string `xml:"device,attr"`
	Driver struct {
		Type string `xml:"type,attr"`
	} `xml:"driver"`
	Source struct {
		File string `xml:"file,attr"`
	} `xml:"source"`
	Target struct {
		Dev string `xml:"dev,attr"`
	} `xml:"target"`
}

var diskDevPattern = regexp.MustCompile(`^[A-Za-z0-9]+$`)

// offlineDomain returns the UUID and the disks of a domain definition. A disk
// that cannot be copied is an error: the VM would use whatever the destination
// has under the same path. So is a device of the host, which the destination
// would take away from itself.
func offlineDomain(definition string) (uuid string, disks []migrationDisk, err error) {
	var dom struct {
		UUID  string       `xml:"uuid"`
		Disks []domainDisk `xml:"devices>disk"`
		// PCI, USB and other devices of the host, by their address on it.
		HostDevices []struct{} `xml:"devices>hostdev"`
		Interfaces  []struct {
			Type string `xml:"type,attr"`
		} `xml:"devices>interface"`
	}
	if err := xml.Unmarshal([]byte(definition), &dom); err != nil {
		return "", nil, fmt.Errorf("cannot read the VM definition: %w", err)
	}
	fromHost := len(dom.HostDevices)
	for _, nic := range dom.Interfaces {
		if nic.Type == "hostdev" {
			fromHost++
		}
	}
	if fromHost > 0 {
		return "", nil, fmt.Errorf("the VM uses %d device(s) of this host (passthrough). On the destination it would take whatever has the same address there, for example a network card; remove them with virsh edit, or move this VM by hand", fromHost)
	}
	for _, d := range dom.Disks {
		if d.Device == "cdrom" || d.Device == "floppy" {
			continue
		}
		if d.Type != "file" || d.Source.File == "" || !diskDevPattern.MatchString(d.Target.Dev) {
			return "", nil, fmt.Errorf("disk %s is not an image file (type %q), so it cannot be copied; move this VM by hand", d.Target.Dev, d.Type)
		}
		format := d.Driver.Type
		if format == "" {
			format = "raw" // libvirt's default
		}
		disks = append(disks, migrationDisk{d.Target.Dev, d.Source.File, format})
	}
	if len(disks) == 0 {
		return "", nil, errors.New("the VM has no disk image to migrate")
	}
	if uuid = strings.TrimSpace(dom.UUID); !commandUUIDPattern.MatchString(uuid) {
		return "", nil, errors.New("the VM definition has no UUID")
	}
	return uuid, disks, nil
}

// nvramFile returns the file with the VM's UEFI variables, or "" if it has none.
func nvramFile(definition string) (string, error) {
	var dom struct {
		NVRAM *struct {
			Path   string `xml:",chardata"`
			Type   string `xml:"type,attr"`
			Source struct {
				File string `xml:"file,attr"`
			} `xml:"source"`
		} `xml:"os>nvram"`
	}
	if err := xml.Unmarshal([]byte(definition), &dom); err != nil {
		return "", fmt.Errorf("cannot read the VM definition: %w", err)
	}
	if dom.NVRAM == nil {
		return "", nil
	}
	if dom.NVRAM.Type != "" && dom.NVRAM.Type != "file" {
		return "", errors.New("the VM's UEFI variables are not in a file, so they cannot be copied; move this VM by hand")
	}
	if dom.NVRAM.Source.File != "" {
		return dom.NVRAM.Source.File, nil
	}
	return strings.TrimSpace(dom.NVRAM.Path), nil
}

var (
	nvramElement = regexp.MustCompile(`(?s)<nvram\b.*?</nvram>`)
	nvramText    = regexp.MustCompile(`(?s)^(<nvram\b[^>]*>)[^<]*(</nvram>)$`)
)

// rewriteNVRAM points the definition at the copy of the UEFI variables.
func rewriteNVRAM(definition, path string) (string, error) {
	var escaped strings.Builder
	_ = xml.EscapeText(&escaped, []byte(path))
	done := false
	out := nvramElement.ReplaceAllStringFunc(definition, func(element string) string {
		if m := nvramText.FindStringSubmatch(element); m != nil {
			done = true
			return m[1] + escaped.String() + m[2]
		}
		done = diskSourceFile.MatchString(element)
		return setAttribute(diskSourceFile, element, path)
	})
	if !done {
		return "", errors.New("the VM definition has no file for UEFI variables to change")
	}
	return out, nil
}

// checkLosses refuses a VM with state that this migration would lose: snapshots
// are inside the disk files and are not converted, a TPM's state cannot be sent
// to another host, and the memory of a saved VM belongs to this definition and
// these files. All of it is deleted from the source at the end.
func checkLosses(vmName, definition string, discardSnapshots bool) error {
	var dom struct {
		TPM []struct {
			Type string `xml:"type,attr"`
		} `xml:"devices>tpm>backend"`
	}
	if err := xml.Unmarshal([]byte(definition), &dom); err != nil {
		return fmt.Errorf("cannot read the VM definition: %w", err)
	}
	for _, tpm := range dom.TPM {
		if tpm.Type == "emulator" {
			return errors.New("the VM has a virtual TPM. Its keys would be lost in an offline migration; start the VM and migrate it live")
		}
	}
	if _, err := nvramFile(definition); err != nil {
		return err
	}
	saved, err := domInfo(vmName, "Managed save:")
	if err != nil {
		return fmt.Errorf("cannot read whether the VM is saved: %w", err)
	}
	if saved == "yes" {
		return errors.New("the VM is saved, not shut down: libvirt keeps its memory in a file (virsh managedsave, or libvirt-guests when the host was restarted), which would be lost in an offline migration. Start the VM, then migrate it")
	}
	if discardSnapshots {
		return nil
	}
	snapshots, err := localVirsh("snapshot-list", "--name", vmName)
	if err != nil {
		return fmt.Errorf("cannot list the VM's snapshots: %w", err)
	}
	if snapshots != "" {
		return fmt.Errorf("the VM has %d snapshot(s), which would be lost in an offline migration; delete them first, or confirm the loss (discard_snapshots=true, in kvmctl --discard-snapshots)",
			len(strings.Split(snapshots, "\n")))
	}
	return nil
}

// startsWithHost reports whether libvirt starts the VM when its host boots.
func startsWithHost(vm string) (bool, error) {
	value, err := domInfo(vm, "Autostart:")
	if err != nil {
		return false, fmt.Errorf("cannot read the VM's autostart setting: %w", err)
	}
	return value == "enable", nil
}

// domInfo returns one line of virsh dominfo, or "" if it is not there.
func domInfo(vm, label string) (string, error) {
	return domInfoFrom(localVirsh, vm, label)
}

func domInfoFrom(virsh virshFunc, vm, label string) (string, error) {
	info, err := virsh("dominfo", vm)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(info, "\n") {
		if value, ok := strings.CutPrefix(line, label); ok {
			return strings.TrimSpace(value), nil
		}
	}
	return "", nil
}

var (
	diskElement     = regexp.MustCompile(`(?s)<disk\b.*?</disk>`)
	diskSourceFile  = regexp.MustCompile(`(<source\b[^>]*?\sfile=)(?:'[^']*'|"[^"]*")`)
	diskDriverType  = regexp.MustCompile(`(<driver\b[^>]*?\stype=)(?:'[^']*'|"[^"]*")`)
	emptyBackingEnd = regexp.MustCompile(`<backingStore\b[^>]*/>`)
)

// rewriteDisks points each moved disk of the definition at its new file and
// format. The copies have no backing files, so that part goes too.
func rewriteDisks(definition string, moved []migrationDisk) (string, error) {
	var failed error
	done := 0
	out := diskElement.ReplaceAllStringFunc(definition, func(disk string) string {
		var d domainDisk
		if err := xml.Unmarshal([]byte(disk), &d); err != nil {
			failed = fmt.Errorf("cannot read a disk of the VM definition: %w", err)
			return disk
		}
		i := slices.IndexFunc(moved, func(m migrationDisk) bool { return m.Dev == d.Target.Dev })
		if i < 0 {
			return disk
		}
		if start := strings.Index(disk, "<backingStore"); start >= 0 {
			const end = "</backingStore>"
			if last := strings.LastIndex(disk, end); last >= 0 {
				disk = disk[:start] + disk[last+len(end):]
			} else {
				disk = emptyBackingEnd.ReplaceAllString(disk, "")
			}
		}
		if !diskSourceFile.MatchString(disk) || !diskDriverType.MatchString(disk) {
			failed = fmt.Errorf("the definition of disk %s has no file or format to change", d.Target.Dev)
			return disk
		}
		disk = setAttribute(diskSourceFile, disk, moved[i].Path)
		disk = setAttribute(diskDriverType, disk, moved[i].Format)
		done++
		return disk
	})
	if failed == nil && done != len(moved) {
		failed = fmt.Errorf("found %d of %d disks in the VM definition", done, len(moved))
	}
	return out, failed
}

var sourceFile = regexp.MustCompile(`<source\b[^>]*\sfile=[^>]*>`)

// allowMissingMedia lets the VM start without a CD or floppy image that the
// destination does not have: libvirt leaves it out then. A VM that was installed
// from an ISO still names it, and would be refused after all disks were copied.
func allowMissingMedia(definition string) string {
	return diskElement.ReplaceAllStringFunc(definition, func(disk string) string {
		var d domainDisk
		if err := xml.Unmarshal([]byte(disk), &d); err != nil || d.Type != "file" || d.Device != "cdrom" && d.Device != "floppy" {
			return disk
		}
		return sourceFile.ReplaceAllStringFunc(disk, func(source string) string {
			if strings.Contains(source, "startupPolicy=") {
				return source
			}
			return strings.Replace(source, "<source", "<source startupPolicy='optional'", 1)
		})
	})
}

// setAttribute replaces the value after the pattern's first group.
func setAttribute(pattern *regexp.Regexp, element, value string) string {
	var escaped strings.Builder
	_ = xml.EscapeText(&escaped, []byte(value))
	return pattern.ReplaceAllStringFunc(element, func(m string) string {
		return pattern.FindStringSubmatch(m)[1] + "'" + escaped.String() + "'"
	})
}

// checkOfflineMigration decides, before anything is changed, whether the VM can
// move to the destination under that name. It returns the VM's UUID and whether
// it runs now.
func checkOfflineMigration(vmName, finalName string, discardSnapshots bool, dst virshFunc) (uuid string, running bool, err error) {
	state, err := localVirsh("domstate", vmName)
	if err != nil {
		return "", false, fmt.Errorf("cannot read the VM's state: %w", err)
	}
	if state != "running" && state != "shut off" {
		return "", false, fmt.Errorf("the VM is %s; an offline migration needs a running or shut-off VM", state)
	}
	definition, err := localVirsh("dumpxml", "--inactive", vmName)
	if err != nil {
		return "", false, fmt.Errorf("cannot read the VM definition: %w", err)
	}
	uuid, disks, err := offlineDomain(definition)
	if err != nil {
		return "", false, err
	}
	if err := checkLosses(vmName, definition, discardSnapshots); err != nil {
		return "", false, err
	}
	if err := checkOtherUsers(vmName, disks); err != nil {
		return "", false, err
	}
	return uuid, state == "running", checkDestinationVMs(uuid, finalName, dst)
}

// checkOtherUsers refuses a VM with a disk that another VM needs, such as the
// base of linked clones: the migration ends with the removal of the disks here.
func checkOtherUsers(vmName string, disks []migrationDisk) error {
	paths := make([]string, len(disks))
	for i, d := range disks {
		paths[i] = d.Path
	}
	user, path, err := diskUser(vmName, paths...)
	if err != nil {
		return fmt.Errorf("cannot check whether other VMs use the disks: %w", err)
	}
	if user != "" {
		return fmt.Errorf("the VM %s on this host also uses %s, which an offline migration would delete here", user, path)
	}
	return nil
}

func checkDestinationVMs(uuid, name string, dst virshFunc) error {
	names, err := dst("list", "--all", "--name")
	if err != nil {
		return fmt.Errorf("cannot list the destination's VMs: %w", err)
	}
	uuids, err := dst("list", "--all", "--uuid")
	if err != nil {
		return fmt.Errorf("cannot list the destination's VMs: %w", err)
	}
	if slices.Contains(virshNames(names), name) {
		other, err := dst("domuuid", name)
		if err != nil {
			return fmt.Errorf("cannot identify %s on the destination: %w", name, err)
		}
		if !strings.EqualFold(other, uuid) {
			return fmt.Errorf("the destination already has another VM called %s", name)
		}
	}
	if !slices.ContainsFunc(strings.Fields(uuids), func(u string) bool { return strings.EqualFold(u, uuid) }) {
		return nil
	}

	// The destination knows this VM already. That is normal only for a definition
	// that an earlier migration could not remove.
	here, err := localVirsh("capabilities")
	if err != nil {
		return fmt.Errorf("cannot identify this host: %w", err)
	}
	there, err := dst("capabilities")
	if err != nil {
		return fmt.Errorf("cannot identify the destination: %w", err)
	}
	if hostUUID(here) == hostUUID(there) {
		return errors.New("source and destination are the same host")
	}
	known, err := dst("domname", uuid)
	if err != nil {
		return fmt.Errorf("cannot identify the VM on the destination: %w", err)
	}
	if known != name {
		return fmt.Errorf("the destination already has this VM under the name %s", known)
	}
	state, err := dst("domstate", name)
	if err != nil {
		return fmt.Errorf("cannot read the VM's state on the destination: %w", err)
	}
	if state != "shut off" {
		return fmt.Errorf("the VM is already %s on the destination", state)
	}
	return checkOldMemory(uuid, dst)
}

// checkOldMemory refuses a destination that knows the VM and has saved its
// memory, from when it ran there before. libvirt keeps that file when the VM
// arrives, and the next start there would continue the old memory, with the old
// definition, on the newer disks.
func checkOldMemory(uuid string, dst virshFunc) error {
	saved, err := domInfoFrom(dst, uuid, "Managed save:")
	if err != nil {
		return fmt.Errorf("cannot check whether the destination has saved memory of the VM: %w", err)
	}
	if saved == "yes" {
		return fmt.Errorf("the destination has saved memory of this VM from when it ran there before; its next start there would load it and damage the disks. If the VM on this host is the current one, run `virsh managedsave-remove %s` on the destination, then migrate again", uuid)
	}
	return nil
}

func hostUUID(capabilities string) string {
	var c struct {
		UUID string `xml:"host>uuid"`
	}
	_ = xml.Unmarshal([]byte(capabilities), &c)
	return c.UUID
}

// stopForMigration shuts the VM down, by force after the timeout. A cancelled
// migration waits for the guest too, because the shutdown request cannot be
// taken back, but never uses force.
func stopForMigration(ctx context.Context, vmName string, timeout time.Duration) error {
	if _, err := localVirsh("shutdown", vmName); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	start := time.Now()
	for time.Since(start) < timeout {
		time.Sleep(migrationPoll)
		if state, _ := localVirsh("domstate", vmName); state == "shut off" {
			return checkCancel(ctx)
		}
		waited := int(time.Since(start).Seconds())
		setMigStatus("shutdown", 5+10*waited/int(timeout.Seconds()), fmt.Sprintf("Waiting for shutdown (%ds)", waited))
	}
	if err := checkCancel(ctx); err != nil {
		return err
	}
	cut, err := cutPower(vmName)
	if cut {
		migStatusMu.Lock()
		migStatus.powerCut = powerCutNote(timeout)
		migStatusMu.Unlock()
	}
	return err
}

// vmLeftOff is the error of a migration that stopped the VM and did not start it
// on the source again.
type vmLeftOff struct{ error }

// restartAfterRollback starts a VM again that the migration has stopped.
func restartAfterRollback(vmName string, wasRunning bool, logStep func(string)) error {
	if state, err := localVirsh("domstate", vmName); !wasRunning || err == nil && state != "shut off" {
		return nil
	}
	if _, err := localVirsh("start", vmName); err != nil {
		logStep("ROLLBACK: failed to restart the source VM: " + err.Error())
		return err
	}
	logStep("ROLLBACK: source VM restarted")
	return nil
}

// rollbackWait is how long a rollback tries to stop the VM on the destination.
var rollbackWait = 2 * time.Minute

// removeFromDestination removes what the migration defined there, by UUID:
// whatever has the name may be another VM. An error means that the VM may still
// run there.
func (m offlineMove) removeFromDestination(uuid string, wait time.Duration) error {
	for end := time.Now().Add(wait); ; time.Sleep(migrationPoll) {
		_, _ = m.undo("destroy", uuid)
		_, _ = m.undo("undefine", uuid, "--nvram", "--managed-save", "--snapshots-metadata")
		active, err := m.undo("list", "--uuid")
		if err == nil && !slices.ContainsFunc(strings.Fields(active), func(u string) bool { return strings.EqualFold(u, uuid) }) {
			return nil
		}
		if err == nil {
			err = errors.New("it cannot be stopped there")
		}
		if time.Now().After(end) {
			return err
		}
	}
}

// proveOnDestination shows that the destination can run the VM: libvirt has
// found and QEMU has opened everything the definition names. The source disks
// are deleted after this. A VM that was shut off is started paused, so that the
// guest does not run, and stopped again.
func proveOnDestination(ctx context.Context, name string, running bool, dst virshFunc) error {
	if running {
		if _, err := dst("start", name); err != nil {
			return fmt.Errorf("start on the destination: %w", err)
		}
		return waitForState(ctx, name, "running", dst)
	}
	if _, err := dst("start", "--paused", name); err != nil {
		return fmt.Errorf("start on the destination: %w", err)
	}
	if err := waitForState(ctx, name, "paused", dst); err != nil {
		return err
	}
	if _, err := dst("destroy", name); err != nil {
		return fmt.Errorf("stop on the destination: %w", err)
	}
	return waitForState(ctx, name, "shut off", dst)
}

func waitForState(ctx context.Context, name, want string, dst virshFunc) error {
	var state string
	var err error
	// A destination that does not answer keeps each virsh for minutes.
	for i, start := 0, time.Now(); i < 30 && time.Since(start) < time.Minute; i++ {
		if err := checkCancel(ctx); err != nil {
			return err
		}
		time.Sleep(migrationPoll)
		if state, err = dst("domstate", name); err == nil && state == want {
			return nil
		}
	}
	return fmt.Errorf("the VM is not %s on the destination (state %q, %v)", want, state, err)
}

// offlineMove is one offline migration. The steps are the same for both ways to
// reach the destination; the functions are what differs.
type offlineMove struct {
	vmName, finalName string
	discardSnapshots  bool
	log               func(string)
	stopTimeout       time.Duration
	dst               virshFunc // stops when the migration is cancelled
	undo              virshFunc // still works after that
	// send copies a compressed disk to a new file on the destination, and
	// returns the disk as it is there. discard removes everything it created.
	send    func(d migrationDisk, copyPath string) (migrationDisk, error)
	discard func()
	// sendNVRAM copies the UEFI variables and returns their path there.
	sendNVRAM func(path string) (string, error)
	edit      func(definition string) string
	define    func(definition string) error
	// sync returns when the defined VM, with these files, is on the storage of
	// the destination.
	sync func(paths []string) error
}

func (m offlineMove) run(ctx context.Context) (err error) {
	setMigStatus("prepare", 2, "Checking the VM and the destination")
	uuid, running, err := checkOfflineMigration(m.vmName, m.finalName, m.discardSnapshots, m.dst)
	if err != nil {
		return err
	}
	autostart, err := startsWithHost(m.vmName)
	if err != nil {
		return err
	}
	workDir, err := newMigrationDir()
	if err != nil {
		return fmt.Errorf("cannot create a folder for the disk copies: %w", err)
	}
	defer os.RemoveAll(workDir)

	defining, starting := false, false
	defer func() {
		if err == nil {
			return
		}
		m.log("ROLLBACK: " + err.Error())
		// Not "failed" yet: the server takes that for the end, and would send
		// its only notification before it is known what became of the VM.
		setMigStatus("rollback", 0, "Rolling back: "+err.Error())
		if starting {
			if lost := m.removeFromDestination(uuid, rollbackWait); lost != nil {
				// Two running copies of a VM are worse than none.
				err = vmLeftOff{fmt.Errorf("%w. %s may run on the destination now, so it stays off here (%v). Only one of them may run: remove it there before you start it here", err, m.finalName, lost)}
				m.log("ROLLBACK incomplete: " + err.Error())
				return
			}
		} else if defining {
			_ = m.removeFromDestination(uuid, 0)
		}
		m.discard()
		if off := restartAfterRollback(m.vmName, running, m.log); off != nil {
			err = vmLeftOff{fmt.Errorf("%w. %s could not be started again on this host: %v", err, m.vmName, off)}
		}
	}()

	if running {
		setMigStatus("shutdown", 5, "Shutting down "+m.vmName)
		m.log("shutting down VM")
		if err := stopForMigration(ctx, m.vmName, m.stopTimeout); err != nil {
			return err
		}
	}
	setMigStatus("shutdown", 15, m.vmName+" is shut off")

	// Read again: the definition may have changed until the VM was off. With
	// --security-info, or the consoles have no password on the destination.
	definition, err := localVirsh("dumpxml", "--inactive", "--security-info", m.vmName)
	if err != nil {
		return fmt.Errorf("dumpxml: %w", err)
	}
	sourceUUID, disks, err := offlineDomain(definition)
	if err != nil {
		return err
	}
	if !strings.EqualFold(sourceUUID, uuid) {
		// Rollback must not restart a different guest under the old name.
		running = false
		return vmLeftOff{fmt.Errorf("the source UUID changed for %s after preflight. Check VM %s on the source host before restarting it", m.vmName, uuid)}
	}

	// What is copied must be what is removed at the end.
	before := map[string]os.FileInfo{}
	for _, d := range disks {
		if before[d.Path], err = os.Stat(d.Path); err != nil {
			return err
		}
	}
	unchanged := func() error {
		state, err := localVirsh("domstate", m.vmName)
		if err != nil {
			return err
		}
		if state = strings.TrimSpace(state); state != "shut off" {
			return fmt.Errorf("the VM is %s on this host again; it stays here", state)
		}
		for _, d := range disks {
			now, err := os.Stat(d.Path)
			if err != nil {
				return err
			}
			if was := before[d.Path]; !now.ModTime().Equal(was.ModTime()) || now.Size() != was.Size() {
				return fmt.Errorf("%s changed while it was copied; the VM stays here", d.Path)
			}
		}
		return checkOtherUsers(m.vmName, disks)
	}

	var moved []migrationDisk
	for i, d := range disks {
		if err := checkCancel(ctx); err != nil {
			return err
		}
		setMigStatus("convert", 15+35*i/len(disks), "Compressing "+d.Dev+" (qemu-img convert -c)")
		start := time.Now()
		copyPath := filepath.Join(workDir, d.Dev+".qcow2")
		if out, err := exec.CommandContext(ctx, "qemu-img", "convert", "-f", d.Format, "-c", "-O", "qcow2", d.Path, copyPath).CombinedOutput(); err != nil {
			return fmt.Errorf("qemu-img convert failed for %s: %s", d.Dev, strings.TrimSpace(string(out)))
		}
		size := int64(0)
		if fi, err := os.Stat(copyPath); err == nil {
			size = fi.Size() / (1024 * 1024)
		}
		m.log(fmt.Sprintf("compressed %s to %d MB in %ds", d.Path, size, int(time.Since(start).Seconds())))
		if err := checkCancel(ctx); err != nil {
			return err
		}
		setMigStatus("transfer", 50+35*i/len(disks), fmt.Sprintf("Transferring %s (%d MB)", d.Dev, size))
		start = time.Now()
		sent, err := m.send(d, copyPath)
		if err != nil {
			return err
		}
		m.log(fmt.Sprintf("transferred %s to %s in %ds", d.Dev, sent.Path, int(time.Since(start).Seconds())))
		os.Remove(copyPath)
		moved = append(moved, sent)
	}
	if definition, err = rewriteDisks(definition, moved); err != nil {
		return err
	}
	var files []string
	for _, d := range moved {
		files = append(files, d.Path)
	}
	definition = allowMissingMedia(definition)
	nvram, err := nvramFile(definition)
	if err != nil {
		return err
	}
	// libvirt creates the file when the VM starts for the first time.
	if _, statErr := os.Stat(nvram); nvram != "" && !errors.Is(statErr, os.ErrNotExist) {
		sent, err := m.sendNVRAM(nvram)
		if err != nil {
			return fmt.Errorf("copy the UEFI variables: %w", err)
		}
		if definition, err = rewriteNVRAM(definition, sent); err != nil {
			return err
		}
		files = append(files, sent)
		m.log("transferred the UEFI variables to " + sent)
	}
	definition = m.edit(definition)

	if err := checkCancel(ctx); err != nil {
		return err
	}
	if err := unchanged(); err != nil {
		return err
	}
	setMigStatus("define", 88, "Defining VM on the destination")
	defining = true
	if err := m.define(definition); err != nil {
		return fmt.Errorf("define on the destination: %w", err)
	}
	// Before the start: a rollback would lose what the guest has written there.
	setMigStatus("define", 90, "Writing the disks to the storage of the destination")
	if err := m.sync(files); err != nil {
		return fmt.Errorf("the destination did not confirm that the disks are on its storage: %w", err)
	}
	if err := checkCancel(ctx); err != nil {
		return err
	}
	setMigStatus("start", 93, "Checking that "+m.finalName+" can run on the destination")
	starting = true
	if err := proveOnDestination(ctx, m.finalName, running, m.dst); err != nil {
		return err
	}
	if autostart {
		if _, err := m.dst("autostart", m.finalName); err != nil {
			return fmt.Errorf("turn on autostart on the destination: %w", err)
		}
	}
	m.log("VM verified on the destination")
	if err := unchanged(); err != nil {
		return err
	}

	// The destination has the VM now: from here on nothing is rolled back.
	setMigStatus("cleanup", 98, "Cleaning up source host")
	// Address the original domain even if its name was reused. Returning a
	// migration error here would roll back an already verified destination.
	if _, err := undefineVM(uuid); err != nil {
		m.log("warning: undefine on the source failed: " + err.Error())
		warning := "Source definition may remain. Do not start the source VM. Its disks were retained."
		if _, disableErr := localVirsh("autostart", uuid, "--disable"); disableErr != nil {
			m.log("warning: cannot disable source autostart: " + disableErr.Error())
			warning += " Check source autostart before restarting the host."
		} else {
			warning += " Source autostart disabled."
		}
		migStatusMu.Lock()
		migStatus.cleanupWarning = warning
		migStatusMu.Unlock()
		return nil
	}
	for _, d := range disks {
		if err := os.Remove(d.Path); err != nil {
			m.log("warning: could not remove source disk: " + err.Error())
		} else {
			m.log("removed source disk: " + d.Path)
		}
	}
	return nil
}

// createVolume creates a volume with the first free name. libvirt refuses a
// name that is taken, so no existing disk is ever replaced.
func createVolume(dst virshFunc, pool, base, format string, size uint64) (string, error) {
	ext := map[string]string{"qcow2": ".qcow2", "raw": ".fd"}[format]
	_, _ = dst("pool-refresh", pool) // files that libvirt has not seen yet
	for i := 1; i <= 100; i++ {
		volume := numbered(base, i) + ext
		_, err := dst("vol-create-as", pool, volume, fmt.Sprint(size), "--format", format)
		if err == nil {
			return volume, nil
		}
		if _, missing := dst("vol-info", "--pool", pool, volume); missing != nil {
			return "", fmt.Errorf("vol-create-as: %w", err)
		}
	}
	return "", fmt.Errorf("no free name for %s in pool %s", base, pool)
}

// createRemoteFile is createVolume for a file in the destination's image folder.
func createRemoteFile(dest, base, ext string) (string, error) {
	var names []string
	for i := 1; i <= 100; i++ {
		names = append(names, shellQuote(imageDir+"/"+numbered(base, i)+ext))
	}
	// noclobber (set -C) creates the file only if nothing has that name.
	return sshOutput(dest, `umask 077; for f in `+strings.Join(names, " ")+`; do
if (set -C; : >"$f") 2>/dev/null; then echo "$f"; exit 0; fi
[ -e "$f" ] || { echo "cannot create $f" >&2; exit 1; }
done; echo "no free name" >&2; exit 1`)
}

func numbered(base string, i int) string {
	if i == 1 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, i)
}
