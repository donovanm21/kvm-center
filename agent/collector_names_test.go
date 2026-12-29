package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// libvirt allows spaces in names. The tables of virsh are ambiguous then.
func TestNamesWithSpacesAreReported(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case "$*" in
"list --all --name") printf 'web\nweb test\n\n' ;;
"list --all") printf ' Id   Name       State\n----\n 1    web        running\n -    web test   shut off\n\n' ;;
"dominfo web") printf 'Name:  web\nUUID:  11111111-1111-4111-8111-111111111111\nState: running\n' ;;
"dominfo web test") [ $# = 2 ] && printf 'Name:  web test\nUUID:  22222222-2222-4222-8222-222222222222\nState: shut off\n' ;;
"pool-list --all --name") printf 'default\ntwo words\n\n' ;;
"pool-list --all") printf ' Name        State      Autostart\n----\n default     active     yes\n two words   inactive   no\n\n' ;;
"pool-info default") printf 'State:     running\nCapacity:  2.00 GiB\n' ;;
"pool-info two words") [ $# = 2 ] && printf 'State:     inactive\n' ;;
"pool-dumpxml default") echo "<pool type='dir'><target><path>/a</path></target></pool>" ;;
"pool-dumpxml two words") echo "<pool type='fs'><target><path>/b c</path></target></pool>" ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	vms, err := listVMs()
	if err != nil || len(vms) != 2 {
		t.Fatalf("%d VMs: %+v, %v", len(vms), vms, err)
	}
	for i, want := range []models.VM{
		{Name: "web", UUID: "11111111-1111-4111-8111-111111111111", State: models.VMRunning},
		{Name: "web test", UUID: "22222222-2222-4222-8222-222222222222", State: models.VMStopped},
	} {
		if got := vms[i]; got.Name != want.Name || got.UUID != want.UUID || got.State != want.State {
			t.Errorf("VM %d is %q, %s, %s", i, got.Name, got.UUID, got.State)
		}
	}

	pools, err := listStoragePools()
	if err != nil || len(pools) != 2 {
		t.Fatalf("%d pools: %+v, %v", len(pools), pools, err)
	}
	for i, want := range []models.StoragePool{
		{Name: "default", State: "running", PoolType: "dir", Path: "/a", CapacityGB: 2},
		{Name: "two words", State: "inactive", PoolType: "fs", Path: "/b c"},
	} {
		if pools[i] != want {
			t.Errorf("pool %d is %+v", i, pools[i])
		}
	}
}

func TestDestinationVMWithASpaceIsNoticed(t *testing.T) {
	dst := func(args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "list --all --name":
			return "other\nmy vm\n", nil
		case "list --all --uuid", "domuuid my vm":
			return "22222222-2222-4222-8222-222222222222", nil
		}
		t.Fatalf("unexpected virsh %q", args)
		return "", nil
	}
	if err := checkDestinationVMs("11111111-1111-4111-8111-111111111111", "my vm", dst); err == nil || !strings.Contains(err.Error(), "another VM") {
		t.Errorf("got %v", err)
	}
}
