package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// Like libvirt, this virsh keeps the saved memory of a VM when a snapshot is
// restored, and starts the VM from it afterwards.
const savedVirsh = `#!/bin/sh
image=$(dirname "$0")/saved
case "$*" in
"snapshot-revert --force -- web broken") echo "error: Domain snapshot not found" >&2; exit 1 ;;
"snapshot-revert --force -- web "*) echo "Domain snapshot reverted" ;;
"managedsave-remove web")
  [ -e "$0.stuck" ] && { echo "error: cannot acquire state change lock" >&2; exit 1; }
  rm -f "$image" ;;
"domstate web") echo "shut off" ;;
"dominfo web")
  printf 'State:          shut off\nMax memory:     65536 KiB\nUsed memory:    65536 KiB\n'
  [ -e "$image" ] && echo "Managed save:   yes" || echo "Managed save:   no" ;;
"setmaxmem web 131072 --config" | "setmem web 131072 --config") ;;
"change-media web sda --eject --config") echo "Successfully ejected media." ;;
"dumpxml"*) echo "<domain><memory unit='KiB'>65536</memory></domain>" ;;
*) echo "error: not expected: $*" >&2; exit 1 ;;
esac
`

func installSavedVirsh(t *testing.T, saved bool) (dir, image string) {
	t.Helper()
	dir = t.TempDir()
	image = filepath.Join(dir, "saved")
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(savedVirsh), 0o700); err != nil {
		t.Fatal(err)
	}
	if saved {
		if err := os.WriteFile(image, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir, image
}

func runSaved(action string, params map[string]string) string {
	w := httptest.NewRecorder()
	runCommandBody(w, models.CommandRequest{Action: action, VMName: "web", Params: params})
	return w.Body.String()
}

func TestRevertDropsTheSavedMemory(t *testing.T) {
	dir, image := installSavedVirsh(t, true)
	exists := func() bool { _, err := os.Stat(image); return err == nil }

	if got := runSaved("REVERT_SNAPSHOT", map[string]string{"name": "broken"}); !strings.Contains(got, `"success":false`) || !exists() {
		t.Fatalf("a revert that failed: %s, saved memory kept: %v", got, exists())
	}

	stuck := filepath.Join(dir, "virsh.stuck")
	if err := os.WriteFile(stuck, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := runSaved("REVERT_SNAPSHOT", map[string]string{"name": "s1"})
	if !strings.Contains(got, `"success":false`) || !strings.Contains(got, "the snapshot was restored, but") || !strings.Contains(got, "state change lock") {
		t.Errorf("memory that stays is not reported: %s", got)
	}

	if err := os.Remove(stuck); err != nil {
		t.Fatal(err)
	}
	if got := runSaved("REVERT_SNAPSHOT", map[string]string{"name": "s1"}); !strings.Contains(got, `"success":true`) || exists() {
		t.Errorf("answer %s, saved memory still there: %v", got, exists())
	}
}

func TestChangesOfASavedVMSayWhenTheyApply(t *testing.T) {
	const note = "the VM is saved, not shut down"
	for _, saved := range []bool{true, false} {
		installSavedVirsh(t, saved)
		for action, params := range map[string]map[string]string{
			"EDIT_VM":      {"mem_mb": "128"},
			"CHANGE_MEDIA": {"media_action": "eject", "target": "sda"},
		} {
			got := runSaved(action, params)
			if !strings.Contains(got, `"success":true`) || strings.Contains(got, note) != saved {
				t.Errorf("%s, saved %v: %s", action, saved, got)
			}
		}
	}
}
