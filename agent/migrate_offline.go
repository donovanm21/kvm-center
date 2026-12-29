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
	return outputOf(exec.Command("ssh", "-i", migratorKey, "-o", sshStrictHostKeyOpt(), "-o", "BatchMode=yes",
		migratorUser+"@"+dest, cmd))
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
// has under the same path.
func offlineDomain(definition string) (uuid string, disks []migrationDisk, err error) {
	var dom struct {
		UUID  string       `xml:"uuid"`
		Disks []domainDisk `xml:"devices>disk"`
	}
	if err := xml.Unmarshal([]byte(definition), &dom); err != nil {
		return "", nil, fmt.Errorf("cannot read the VM definition: %w", err)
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
func checkOfflineMigration(vmName, finalName string, dst virshFunc) (uuid string, running bool, err error) {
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
	if uuid, _, err = offlineDomain(definition); err != nil {
		return "", false, err
	}
	return uuid, state == "running", checkDestinationVMs(uuid, finalName, dst)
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
	if slices.Contains(strings.Fields(names), name) {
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
	_, err := localVirsh("destroy", vmName)
	if state, _ := localVirsh("domstate", vmName); state != "shut off" {
		return fmt.Errorf("the VM could not be stopped: %v", err)
	}
	return nil
}

// restartAfterRollback starts a VM again that the migration has stopped.
func restartAfterRollback(vmName string, wasRunning bool, logStep func(string)) {
	if state, _ := localVirsh("domstate", vmName); !wasRunning || state != "shut off" {
		return
	}
	if _, err := localVirsh("start", vmName); err != nil {
		logStep("ROLLBACK: failed to restart the source VM: " + err.Error())
		return
	}
	logStep("ROLLBACK: source VM restarted")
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
	for i := 0; i < 30; i++ {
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
	log               func(string)
	stopTimeout       time.Duration
	dst               virshFunc // stops when the migration is cancelled
	undo              virshFunc // still works after that
	// send copies a compressed disk to a new file on the destination, and
	// returns the disk as it is there. discard removes everything it created.
	send    func(d migrationDisk, copyPath string) (migrationDisk, error)
	discard func()
	edit    func(definition string) string
	define  func(definition string) error
}

func (m offlineMove) run(ctx context.Context) (err error) {
	setMigStatus("prepare", 2, "Checking the VM and the destination")
	uuid, running, err := checkOfflineMigration(m.vmName, m.finalName, m.dst)
	if err != nil {
		return err
	}
	workDir, err := newMigrationDir()
	if err != nil {
		return fmt.Errorf("cannot create a folder for the disk copies: %w", err)
	}
	defer os.RemoveAll(workDir)

	defining := false
	defer func() {
		if err == nil {
			return
		}
		m.log("ROLLBACK: " + err.Error())
		setMigStatus("failed", 0, "Rolling back: "+err.Error())
		if defining {
			// By UUID: whatever has the name may be another VM.
			_, _ = m.undo("destroy", uuid)
			_, _ = m.undo("undefine", uuid, "--nvram", "--managed-save", "--snapshots-metadata")
		}
		m.discard()
		restartAfterRollback(m.vmName, running, m.log)
	}()

	if running {
		setMigStatus("shutdown", 5, "Shutting down "+m.vmName)
		m.log("shutting down VM")
		if err := stopForMigration(ctx, m.vmName, m.stopTimeout); err != nil {
			return err
		}
	}
	setMigStatus("shutdown", 15, m.vmName+" is shut off")

	// Read again: the definition may have changed until the VM was off.
	definition, err := localVirsh("dumpxml", "--inactive", m.vmName)
	if err != nil {
		return fmt.Errorf("dumpxml: %w", err)
	}
	_, disks, err := offlineDomain(definition)
	if err != nil {
		return err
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
	definition = m.edit(definition)

	if err := checkCancel(ctx); err != nil {
		return err
	}
	setMigStatus("define", 88, "Defining VM on the destination")
	defining = true
	if err := m.define(definition); err != nil {
		return fmt.Errorf("define on the destination: %w", err)
	}
	setMigStatus("start", 93, "Checking that "+m.finalName+" can run on the destination")
	if err := proveOnDestination(ctx, m.finalName, running, m.dst); err != nil {
		return err
	}
	m.log("VM verified on the destination")

	// The destination has the VM now: from here on nothing is rolled back.
	setMigStatus("cleanup", 98, "Cleaning up source host")
	if _, err := localVirsh("undefine", m.vmName, "--nvram", "--managed-save", "--snapshots-metadata"); err != nil {
		m.log("warning: undefine on the source failed: " + err.Error() + ", clean up manually")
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
func createVolume(dst virshFunc, pool, base string, size uint64) (string, error) {
	_, _ = dst("pool-refresh", pool) // files that libvirt has not seen yet
	for i := 1; i <= 100; i++ {
		volume := numbered(base, i) + ".qcow2"
		_, err := dst("vol-create-as", pool, volume, fmt.Sprint(size), "--format", "qcow2")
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
