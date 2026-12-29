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
		"REVERT_SNAPSHOT": "snapshot-revert options: [--force] operands: [vm] [" + name + "]",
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
