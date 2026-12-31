package main

import (
	"testing"

	"kvm-center/internal/models"
)

func TestBusyInventoryNameReuse(t *testing.T) {
	const old = "11111111-1111-4111-8111-111111111111"
	const current = "22222222-2222-4222-8222-222222222222"
	virshAnswers(t, `
"dominfo web") printf "UUID: %s\nState: running\nMax memory: 131072 KiB\nUsed memory: 131072 KiB\n" "$INFO_ID" ;;
"dumpxml web") echo "<domain><name>web</name><uuid>$XML_ID</uuid><devices>
 <disk type='volume' device='disk'><source pool='offline' volume='web.qcow2'/><target dev='vda'/></disk>
 <disk type='file' device='disk'><source file='/shared.qcow2'/><target dev='vdb'/></disk>
 </devices></domain>" ;;
"domcontrol web") echo 'occupied (47.085s)' ;;
"snapshot-list web --name") exit 0 ;;
"vol-path --pool offline web.qcow2") exit 1 ;;
"domstats --cpu-total --nowait 22222222-2222-4222-8222-222222222222"|"domstats --cpu-total --nowait 11111111-1111-4111-8111-111111111111") printf "Domain: 'web'\n  cpu.time=123456\n" ;;
`)
	prior := lastVMs.Swap(&[]models.VM{{Name: "web", UUID: old, MemUsageMB: 96, AllDisks: []models.VMDisk{
		{Target: "vda", SourcePool: "offline", SourceVolume: "web.qcow2", Path: "/old.qcow2", CapacityGB: 80, AllocGB: 50},
		{Target: "vdb", Path: "/shared.qcow2", CapacityGB: 40, AllocGB: 10},
	}}})
	defer lastVMs.Store(prior)
	defer hangingNow.Store(hangingNow.Load())
	defer sweepVMCPU(nil)
	for _, tc := range []struct{ name, info, xml string }{
		{"same guest", old, old}, {"replacement", current, current}, {"changed during poll", old, current},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("INFO_ID", tc.info)
			t.Setenv("XML_ID", tc.xml)
			vm, err := buildVM("web")
			if err != nil || vm.UUID != tc.xml || vm.State != models.VMRunning || len(vm.AllDisks) != 2 {
				t.Fatal(err, vm)
			}
			a, b := vm.AllDisks[0], vm.AllDisks[1]
			if tc.xml == old {
				if vm.MemUsageMB != 96 || a.Path != "/old.qcow2" || vm.DiskTotalGB != 80 || vm.DiskUsageGB != 50 || b.CapacityGB != 40 || b.AllocGB != 10 {
					t.Errorf("lost cached values: %+v", vm)
				}
			} else if vm.MemUsageMB != 0 || a.Path != "" || vm.DiskTotalGB != 0 || vm.DiskUsageGB != 0 || b.CapacityGB != 0 || b.AllocGB != 0 {
				t.Errorf("replacement inherited %d MiB and disks %+v", vm.MemUsageMB, vm.AllDisks)
			}
		})
	}
}
