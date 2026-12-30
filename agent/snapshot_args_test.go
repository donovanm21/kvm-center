package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// A stand-in that reads arguments as virsh does: every one that starts with
// "--" is an option, until a bare "--". It logs what is left as the operands.
const argsVirsh = `#!/bin/sh
cmd=$1; shift
options=; operands=; ended=
for a; do
  case "$ended$a" in
  --) ended=1; continue ;;
  --*) options="$options [$a]" ;;
  *) operands="$operands [$a]" ;;
  esac
done
echo "$cmd options:$options operands:$operands" >>"$VIRSH_LOG"
`

func TestSnapshotNamesAreNeverOptions(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "log")
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(argsVirsh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("VIRSH_LOG", logFile)
	const name = "--diskspec=vda,snapshot=external,file=/dev/sdb"
	for action, want := range map[string]string{
		"SNAPSHOT":        "snapshot-create-as options: operands: [vm] [" + name + "]",
		"REVERT_SNAPSHOT": "snapshot-revert options: [--force] operands: [vm] [" + name + "]\nmanagedsave-remove options: operands: [vm]",
		"DELETE_SNAPSHOT": "snapshot-delete options: operands: [vm] [" + name + "]",
	} {
		_ = os.Remove(logFile)
		runCommandBody(httptest.NewRecorder(), models.CommandRequest{Action: action, VMName: "vm", Params: map[string]string{"name": name}})
		got, err := os.ReadFile(logFile)
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("%s ran\n%s\nwant\n%s", action, got, want)
		}
	}

	_ = os.Remove(logFile)
	_, _ = listSnapshots("--name")
	got, _ := os.ReadFile(logFile)
	if want := "snapshot-list options: [--parent] operands: [--name]\nsnapshot-current options: [--name] operands: [--name]\n"; string(got) != want {
		t.Errorf("listing ran\n%s\nwant\n%s", got, want)
	}
}

// Only the record of an external snapshot may go without its data.
func TestSnapshotThatCannotBeDeletedKeepsItsRecord(t *testing.T) {
	for location, wantDeleted := range map[string]bool{"internal": false, "external": true} {
		t.Run(location, func(t *testing.T) {
			dir := t.TempDir()
			script := `#!/bin/sh
case "$*" in
"snapshot-delete -- vm s1") echo "error: Timed out during operation: cannot acquire state change lock" >&2; exit 1 ;;
"snapshot-info -- vm s1") printf 'Name:           s1\nState:          running\nLocation:       ` + location + `\n' ;;
"snapshot-delete --metadata -- vm s1") touch "$0.record-deleted"; echo "Domain snapshot s1 deleted" ;;
*) echo "error: not expected: $*" >&2; exit 1 ;;
esac
`
			if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			w := httptest.NewRecorder()
			handleDeleteSnapshot(w, models.CommandRequest{Params: map[string]string{"name": "s1"}}, "vm")
			_, err := os.Stat(filepath.Join(dir, "virsh.record-deleted"))
			if deleted := err == nil; deleted != wantDeleted {
				t.Errorf("record deleted: %v", deleted)
			}
			if failed := strings.Contains(w.Body.String(), "cannot acquire state change lock"); failed == wantDeleted {
				t.Errorf("answer %s", w.Body)
			}
		})
	}
}
