package main

import (
	"testing"

	"kvm-center/internal/models"
)

func TestVolumePathAfterDiskChange(t *testing.T) {
	virshAnswers(t, `
"dominfo web") printf "UUID: 22222222-2222-4222-8222-222222222222\nState: shut off\n" ;;
"dumpxml web") echo "<domain><devices><disk type='volume' device='disk'><source pool='$POOL' volume='$VOL'/><target dev='vda'/></disk></devices></domain>" ;;
"snapshot-list web --name") exit 0 ;;
"vol-path --pool $POOL $VOL") [ "$ONLINE" = yes ] || exit 1; echo "/$POOL/$VOL" ;;
`)
	prior := lastVMs.Swap(nil)
	defer lastVMs.Store(prior)
	read := func(pool, volume, online, want string) models.VM {
		t.Helper()
		t.Setenv("POOL", pool)
		t.Setenv("VOL", volume)
		t.Setenv("ONLINE", online)
		vm, err := buildVM("web")
		if err != nil || len(vm.AllDisks) != 1 || vm.AllDisks[0].Path != want || vm.DiskPath != want {
			t.Fatalf("%s/%s online=%s: want %q, got %q and %+v, err=%v", pool, volume, online, want, vm.DiskPath, vm.AllDisks, err)
		}
		return vm
	}
	initial := read("images", "old.raw", "yes", "/images/old.raw")
	lastVMs.Store(&[]models.VM{initial})
	retained := read("images", "old.raw", "no", "/images/old.raw")
	lastVMs.Store(&[]models.VM{retained})
	read("other", "old.raw", "no", "")
	changed := read("images", "new.raw", "no", "")
	lastVMs.Store(&[]models.VM{changed})
	read("images", "new.raw", "yes", "/images/new.raw")
}
