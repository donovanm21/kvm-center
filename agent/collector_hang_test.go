package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// When a storage is gone, the QEMU of every VM on it hangs. libvirt still
// answers what it knows itself, and domcontrol says that QEMU is occupied. The
// host must go on reporting, the VMs must keep their hardware, and the agent must
// not use up the workers of libvirtd, which wait as long as QEMU hangs.
func TestManyVMsThatHang(t *testing.T) {
	reset := func() {
		lastVMs.Store(nil)
		hangingBefore.Store(0)
		clear(hangTimes)
		sweepVMCPU(nil)
	}
	vmTimeout = 2 * time.Second // a busy computer needs a good part of it for a VM that answers
	reset()
	t.Cleanup(func() { vmTimeout = 10 * time.Second; reset() })
	bin := t.TempDir()
	script := `#!/bin/sh
all="$*"; name=${all#*vm}; name=vm${name%%[!0-9]*}
state=running; [ "$name" = vm20 ] && state='shut off'
ask() { # what needs QEMU or its files
	[ -e "$0.hangs" ] || return 0
	echo "$name" >> "$0.asked"
	exec sleep 30
}
case "$1" in
list) for i in $(seq 20); do echo "vm$i"; done ;;
dominfo) printf 'UUID: 11111111-1111-4111-8111-1111111111%02d\n' "${name#vm}"; echo "State: $state" ;;
dumpxml) source="file='/images/$2.qcow2'"; case $2 in vm3|vm20) source="pool='images' volume='$2.qcow2'" ;; esac
	echo "<domain><devices><disk type='file' device='disk'><source $source/><target dev='vda'/></disk><interface type='bridge'><mac address='52:54:00:00:00:01'/><source bridge='br0'/></interface></devices></domain>" ;;
snapshot-list) echo one ;;
domcontrol) if grep -qsx "$name" "$0.asked"; then echo 'occupied (47.085s)'; else echo ok; fi ;;
domblkinfo) [ "$name" = vm20 ] && { echo "error: internal error: missing storage backend for 'volume' storage" >&2; exit 1; }
	ask; echo "Capacity: 10737418240"; echo "Allocation: 1073741824" ;;
dommemstat) ask; printf 'actual 4194304\navailable 4194304\nunused 1048576\n' ;;
vol-path) [ "$2 $3" = "--pool images" ] && echo "/images/$4" && echo ;;
vol-info) ask; [ "$2 $3 $4" = "--bytes --pool images" ] && printf 'Name:           %s\nType:           file\nCapacity:       10737418240 bytes\nAllocation:     1073741824 bytes\n' "$5" ;;
domstats) printf "Domain: '%s'\n  cpu.time=1\n" "$name" ;;
esac
`
	virsh := filepath.Join(bin, "virsh")
	if err := os.WriteFile(virsh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	for round, hang := range []bool{false, true, true, true, false, false} {
		if hang {
			if err := os.WriteFile(virsh+".hangs", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		} else {
			os.Remove(virsh + ".hangs")
			os.Remove(virsh + ".asked")
		}
		start := time.Now()
		vms, err := listVMs()
		if err != nil || len(vms) != 20 {
			t.Fatalf("round %d: %d VMs, %v", round, len(vms), err)
		}
		// One after the other they need 40 seconds.
		if took := time.Since(start); hang && took > 15*time.Second {
			t.Errorf("round %d: the report took %s", round, took)
		}
		for i, vm := range vms {
			state, memory := models.VMRunning, uint64(3072)
			if i == 19 {
				state, memory = models.VMStopped, 0
			}
			if vm.Name != fmt.Sprint("vm", i+1) || vm.State != state || vm.MemUsageMB != memory || len(vm.Networks) != 1 || vm.SnapshotCount != 1 ||
				len(vm.AllDisks) != 1 || vm.AllDisks[0].Path != "/images/"+vm.Name+".qcow2" || vm.AllDisks[0].CapacityGB != 10 || vm.DiskUsageGB != 1 {
				t.Errorf("round %d: %+v", round, vm)
			}
		}
		if asked, _ := os.ReadFile(virsh + ".asked"); hang {
			seen := map[string]bool{}
			for _, name := range strings.Fields(string(asked)) {
				if seen[name] {
					t.Errorf("round %d: %s was asked again while it hangs", round, name)
				}
				seen[name] = true
			}
			if len(seen) >= 2*maxHanging {
				t.Errorf("round %d: %d VMs were asked; each keeps a worker of libvirtd", round, len(seen))
			}
		}
	}
}
