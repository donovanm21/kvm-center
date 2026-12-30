package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// When a storage is gone, the QEMU of every VM on it hangs. libvirt still
// answers dominfo and dumpxml then, but not what it has to ask QEMU. The host
// must go on reporting, and the VMs must keep their hardware.
func TestManyVMsThatHang(t *testing.T) {
	vmTimeout = 500 * time.Millisecond
	lastVMs.Store(nil)
	t.Cleanup(func() { vmTimeout = 10 * time.Second; lastVMs.Store(nil); sweepVMCPU(nil) })
	bin := t.TempDir()
	script := `#!/bin/sh
case "$1" in
list) for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16; do echo "vm$i"; done ;;
dominfo) echo "UUID: 11111111-1111-4111-8111-1111111111${2#vm}"; echo "State: running" ;;
dumpxml) echo "<domain><devices><disk type='file' device='disk'><source file='/images/$2.qcow2'/><target dev='vda'/></disk><interface type='bridge'><mac address='52:54:00:00:00:01'/><source bridge='br0'/></interface></devices></domain>" ;;
snapshot-list) echo one ;;
domblkinfo) [ -e "$0.hangs" ] && exec sleep 30; echo "Capacity: 10737418240"; echo "Allocation: 1073741824" ;;
*) [ -e "$0.hangs" ] && exec sleep 30 ;;
esac
`
	virsh := filepath.Join(bin, "virsh")
	if err := os.WriteFile(virsh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	for _, hang := range []bool{false, true, true} {
		if hang {
			if err := os.WriteFile(virsh+".hangs", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		vms, err := listVMs()
		if err != nil || len(vms) != 16 {
			t.Fatalf("%d VMs, %v", len(vms), err)
		}
		// One after the other they need 8 seconds.
		if took := time.Since(start); hang && took > 4*time.Second {
			t.Errorf("the report took %s", took)
		}
		for i, vm := range vms {
			if i > 0 && vm.Name == vms[i-1].Name || len(vm.Networks) != 1 || vm.SnapshotCount != 1 ||
				len(vm.AllDisks) != 1 || vm.AllDisks[0].Path != "/images/"+vm.Name+".qcow2" || vm.AllDisks[0].CapacityGB != 10 || vm.DiskUsageGB != 1 {
				t.Errorf("hang %v: %+v", hang, vm)
			}
		}
		if vms[0].Name != "vm1" || vms[15].Name != "vm16" {
			t.Errorf("another order: %s … %s", vms[0].Name, vms[15].Name)
		}
	}
}
