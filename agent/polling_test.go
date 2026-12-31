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

// virshAnswers answers with the given cases of a shell script. The returned
// function gives the commands since its last call.
func virshAnswers(t *testing.T, cases string) (commands func() []string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"$*\" >> \"$0.log\"\ncase \"$*\" in\n" + cases + "\n*) echo \"error: not expected: $*\" >&2; exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	log := filepath.Join(bin, "virsh.log")
	return func() []string {
		out, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
}

// What runs every two or three seconds must not start several commands for
// every VM.
func TestFastPollsUseOneCommandForAllVMs(t *testing.T) {
	fresh := time.Now().Unix()
	commands := virshAnswers(t, fmt.Sprintf(`"domstats --state") cat <<'X'
Domain: 'web 1'
  state.state=1
  state.reason=1

Domain: 'it's off'
  state.state=5
  state.reason=0

X
;;
"list --uuid --name; echo STATS; domstats --list-running --cpu-total --balloon --nowait; echo AFTER; list --uuid --name") cat <<'X'
11111111-1111-4111-8111-111111111111 web 1
22222222-2222-4222-8222-222222222222 no driver

STATS
Domain: 'web 1'
  cpu.time=5000000000
  cpu.user=1
  balloon.current=4194304
  balloon.maximum=8388608
  balloon.unused=1048576
  balloon.available=4000000
  balloon.last-update=%d
  balloon.disk_caches=1048576

Domain: 'no driver'
  cpu.time=1
  balloon.current=2097152
  balloon.last-update=0

Domain: 'new'
  cpu.time=1

AFTER
11111111-1111-4111-8111-111111111111 web 1
22222222-2222-4222-8222-222222222222 no driver
X
;;`, fresh))

	states, err := snapshotVMStates()
	if err != nil || len(states) != 2 || states["web 1"] != "1" || states["it's off"] != "5" {
		t.Errorf("states %v, %v", states, err)
	}
	if got := commands(); len(got) != 1 {
		t.Errorf("the states took %q", got)
	}

	lastVMs.Store(nil)
	if got := liveSamples("host"); len(got) != 0 {
		t.Errorf("samples before the first report: %v", got)
	}
	commands()
	lastVMs.Store(&[]models.VM{
		{Name: "web 1", UUID: "11111111-1111-4111-8111-111111111111", CPUCount: 2, MemUsageMB: 1},
		{Name: "it's off", UUID: "u-off", CPUCount: 1},
		{Name: "no driver", UUID: "22222222-2222-4222-8222-222222222222", CPUCount: 1, MemUsageMB: 2048},
	})
	t.Cleanup(func() { lastVMs.Store(nil) })
	prevVMCPUMu.Lock()
	prevVMCPU["11111111-1111-4111-8111-111111111111"] = struct {
		cpuNs uint64
		ts    time.Time
	}{4_000_000_000, time.Now().Add(-time.Second)}
	prevVMCPUMu.Unlock()
	t.Cleanup(func() { sweepVMCPU(nil) })

	got := liveSamples("host")
	if len(got) != 2 {
		t.Fatalf("samples %v", got)
	}
	// One of two CPUs busy for a second; 4 GB less 1 GB free and 1 GB cache.
	if s := got[0]; s.VmUuid != "11111111-1111-4111-8111-111111111111" || s.HostId != "host" || s.CpuUsage < 40 || s.CpuUsage > 50 || s.MemUsageMb != 2048 {
		t.Errorf("web 1: %v", s)
	}
	if s := got[1]; s.VmUuid != "22222222-2222-4222-8222-222222222222" || s.MemUsageMb != 2048 {
		t.Errorf("without a balloon driver: %v", s)
	}
	if got := commands(); len(got) != 1 {
		t.Errorf("the live values took %q", got)
	}
}

func TestStatesOfAStoppedLibvirtAreAnError(t *testing.T) {
	virshAnswers(t, "")
	if states, err := snapshotVMStates(); err == nil {
		t.Errorf("got %v: every VM would seem to be gone", states)
	}
}

func TestBootReconcileDoesNotWaitForeverForLibvirt(t *testing.T) {
	vmTimeout = 200 * time.Millisecond
	t.Cleanup(func() { vmTimeout = 10 * time.Second })
	virshAnswers(t, "*) exec sleep 30 ;;")
	start := time.Now()
	if state, err := realVirshState("web"); err == nil {
		t.Errorf("state %v", state)
	}
	if exists, err := realVirshSnapshotExists("web", "s1"); err == nil {
		t.Errorf("snapshot %v", exists)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s", took)
	}
}

func TestLiveSamplesNameReuse(t *testing.T) {
	const oldID = "11111111-1111-4111-8111-111111111111"
	const newID = "22222222-2222-4222-8222-222222222222"
	virshAnswers(t, `
"domstats --list-running --cpu-total --balloon --nowait") printf "Domain: 'web'\n  cpu.time=$CPU\n" ;;
"list --uuid --name; echo STATS; domstats --list-running --cpu-total --balloon --nowait; echo AFTER; list --uuid --name")
 printf "%s web\n\nSTATS\nDomain: 'web'\n  cpu.time=$CPU\n\nAFTER\n%s web\n" "$BEFORE" "$AFTER" ;;
`)
	prior := lastVMs.Swap(&[]models.VM{{Name: "web", UUID: oldID, CPUCount: 1, State: models.VMRunning}})
	defer lastVMs.Store(prior)
	defer sweepVMCPU(nil)
	t.Setenv("BEFORE", oldID)
	t.Setenv("AFTER", oldID)
	t.Setenv("CPU", "1")
	if got := liveSamples("host"); len(got) != 1 || got[0].VmUuid != oldID {
		t.Fatalf("initial sample: %v", got)
	}
	t.Setenv("CPU", "5000000000")
	for _, ids := range [][2]string{{newID, newID}, {oldID, newID}, {newID, oldID}} {
		t.Setenv("BEFORE", ids[0])
		t.Setenv("AFTER", ids[1])
		if got := liveSamples("host"); len(got) != 0 {
			t.Errorf("stale or changing identity %v produced %v", ids, got)
		}
	}
	t.Setenv("BEFORE", newID)
	t.Setenv("AFTER", newID)
	lastVMs.Store(&[]models.VM{{Name: "web", UUID: newID, CPUCount: 1, State: models.VMRunning}})
	if got := liveSamples("host"); len(got) != 1 || got[0].VmUuid != newID || got[0].CpuUsage != 0 {
		t.Fatalf("replacement's first sample: %v", got)
	}
}
