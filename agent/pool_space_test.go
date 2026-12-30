package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// virsh pool-info has the figures of the last refresh of the pool.
func TestPoolSpaceIsThatOfTheFileSystem(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case "$1 $2" in
"pool-info off") echo 'State: inactive' ;;
pool-info*) printf 'State: running\nCapacity: 100.00 GiB\nAllocation: 10.00 GiB\nAvailable: 90.00 GiB\n' ;;
"pool-dumpxml lvm") echo "<pool type='logical'><target><path>/dev/vg</path></target></pool>" ;;
"pool-dumpxml gone") echo "<pool type='netfs'><target><path>/gone</path></target></pool>" ;;
pool-dumpxml*) echo "<pool type='dir'><target><path>/pool</path></target></pool>" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	call, limit := statfs, statfsTimeout
	t.Cleanup(func() { statfs, statfsTimeout = call, limit })
	statfsTimeout = 100 * time.Millisecond
	back, asked := make(chan struct{}), make(chan struct{}, 10)
	statfs = func(path string, st *syscall.Statfs_t) error {
		if path == "/gone" {
			asked <- struct{}{}
			<-back
		}
		*st = syscall.Statfs_t{Bsize: 1 << 20, Frsize: 4096, Blocks: 100 << 18, Bfree: 5 << 18, Bavail: 1 << 18}
		return nil
	}
	check := func(name string, capacity, allocation, available float64) {
		t.Helper()
		got := virshPoolInfo(name)
		if (models.StoragePool{CapacityGB: got.CapacityGB, AllocationGB: got.AllocationGB, AvailableGB: got.AvailableGB}) !=
			(models.StoragePool{CapacityGB: capacity, AllocationGB: allocation, AvailableGB: available}) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	check("full", 100, 95, 5)
	check("lvm", 100, 10, 90)
	check("off", 0, 0, 0)
	// An NFS server that is gone: one attempt waits, and libvirt's figures stay.
	for range 3 {
		check("gone", 100, 10, 90)
	}
	if len(asked) != 1 {
		t.Errorf("%d attempts wait for the file system", len(asked))
	}
	close(back)
	for range 100 {
		if _, stuck := stuckFileSystems.Load("/gone"); !stuck {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	check("gone", 100, 95, 5)
}
