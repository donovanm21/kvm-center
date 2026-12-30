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
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"kvm-center/internal/durable"
)

// An offline migration deletes the disks of the source at its end. What the
// destination has received by then may be in its memory only: neither scp nor
// virsh vol-upload waits for the storage, and a power cut would take the VM from
// both hosts. So the source asks the destination to write it out first. libvirt
// has no call for that, so over mTLS the agent there does it.
//
// Writing out says nothing about files that a restart of the destination has cut
// off before. The boot ID shows that there was none since the migration began.

const bootIDFile = "/proc/sys/kernel/random/boot_id"

// libvirtConfigDir is where libvirt keeps the definitions of the VMs.
var libvirtConfigDir = "/etc/libvirt/qemu"

// A destination with much memory and slow disks needs long to write it out.
const destinationSyncWait = 30 * time.Minute

// destinationSyncRetry is how long the source tries to reach the agent of the
// destination, which may be restarting.
var destinationSyncRetry = 2 * time.Minute

var errDestinationRestarted = errors.New("the destination was restarted during the migration, so the copied disks may be incomplete there; migrate again")

// bootID changes with every start of the host.
func bootID() string {
	raw, _ := os.ReadFile(bootIDFile)
	return strings.TrimSpace(string(raw))
}

// handleSyncVM is called by the agent of the source after it has defined the VM
// here. The grant that announced the migration authorises it. It may have
// expired: disks take longer to copy than it is valid.
func handleSyncVM(w http.ResponseWriter, r *http.Request) {
	g := grantForThisHost(w, r, true)
	if g == nil {
		return
	}
	defer startWork("an incoming migration")()
	if err := syncVM(g.VMUUID); err != nil {
		log.Printf("migrate: cannot write out the disks of %s: %v", g.VMUUID, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(grantAnswer{BootID: bootID()})
}

// syncVM returns when the disks, the UEFI variables and the definition of a VM
// are on the storage of this host.
func syncVM(uuid string) error {
	if !commandUUIDPattern.MatchString(uuid) {
		return errors.New("the grant names no VM")
	}
	definition, err := localVirsh("dumpxml", "--inactive", uuid)
	if err != nil {
		return err
	}
	_, disks, err := offlineDomain(definition)
	if err != nil {
		return err
	}
	for _, d := range disks {
		if err := syncFile(d.Path); err != nil {
			return err
		}
	}
	nvram, err := nvramFile(definition)
	if err != nil {
		return err
	}
	if nvram != "" {
		// libvirt creates the file when the VM starts for the first time.
		if err := syncFile(nvram); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := syncPath(libvirtConfigDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// syncFile writes out a file and its name in the folder.
func syncFile(path string) error {
	if err := syncPath(path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrPermission) {
		// Network storage may not let root read the files of QEMU.
		syscall.Sync()
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err := durable.Sync(f); err != nil {
		return fmt.Errorf("write %s to the storage: %w", path, err)
	}
	return nil
}

// syncOnDestination asks the agent of the destination to write out the VM, and
// returns when it has.
func syncOnDestination(ctx context.Context, address, grant, boot string) error {
	ctx, cancel := context.WithTimeout(ctx, destinationSyncWait)
	defer cancel()
	for end := time.Now().Add(destinationSyncRetry); ; time.Sleep(migrationPoll) {
		answer, err := postGrant(ctx, address, "/sync-vm", grant)
		if err == nil {
			return sameBoot(boot, answer.BootID)
		}
		var refused refusedGrant
		if errors.As(err, &refused) || ctx.Err() != nil || time.Now().After(end) {
			return err
		}
	}
}

func sameBoot(before, now string) error {
	if before == "" || now != before {
		return errDestinationRestarted
	}
	return nil
}

// sshSync is syncOnDestination without an agent. The user there may not read the
// folder of the definitions, so everything on that file system is written out.
func sshSync(dest, boot string, paths []string) error {
	var quoted []string
	for _, path := range paths {
		quoted = append(quoted, shellQuote(path))
	}
	now, err := sshOutput(dest, "sync "+strings.Join(quoted, " ")+" && sync -f /etc && cat "+bootIDFile)
	if err != nil {
		return err
	}
	return sameBoot(boot, now)
}

// grantAnswer is what the agent of the destination answers to the source.
type grantAnswer struct {
	// BootID is empty from an agent that has no /sync-vm.
	BootID string `json:"boot_id"`
}

type refusedGrant struct{ error }

// postGrant sends a grant to the agent of the destination.
func postGrant(ctx context.Context, address, path, envelope string) (answer grantAnswer, err error) {
	body, _ := json.Marshal(map[string]string{"grant": envelope})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+address+path, bytes.NewReader(body))
	if err != nil {
		return answer, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return answer, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxGrantRequest))
	if resp.StatusCode != http.StatusOK {
		return answer, refusedGrant{errors.New(cmp.Or(strings.TrimSpace(string(raw)), resp.Status))}
	}
	if err != nil {
		return answer, err
	}
	_ = json.Unmarshal(raw, &answer) // old agents say nothing that matters here
	return answer, nil
}
