package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

const (
	uuidOfSeven = "11111111-1111-4111-8111-111111111111"
	uuidOfOther = "22222222-2222-4222-8222-222222222222"
)

// idFirst is a virsh for the VM "7", which is off, and the VM "other", which
// runs with the ID 7. Like the real one it looks for an ID, a UUID and a name,
// in this order.
const idFirst = `#!/bin/sh
c=$1; shift
if [ $c = list ]; then
  case "$*" in *--uuid*) printf '%s %-30s\n' ` + uuidOfSeven + ` 7 ` + uuidOfOther + ` other; echo ;; *) printf '7\nother\n\n' ;; esac; exit 0
fi
vm=
for a in "$@"; do case $a in
  7|other|` + uuidOfOther + `) vm=other ;;
  ` + uuidOfSeven + `) vm=seven ;;
esac; done
[ "$vm" ] || { echo "error: failed to get domain" >&2; exit 1; }
echo "$c $vm" >>"$0.log"
if [ $vm = seven ]; then uuid=` + uuidOfSeven + ` name=7 state="shut off"; else uuid=` + uuidOfOther + ` name=other state=running; fi
case $c in
dominfo) printf 'Name: %s\nUUID: %s\nState: %s\nCPU(s): 1\n' $name $uuid "$state" ;;
dumpxml) echo "<domain><name>$name</name><uuid>$uuid</uuid></domain>" ;;
domstate) echo "$state" ;;
domuuid) echo $uuid ;;
domname) echo $name ;;
vncdisplay) [ $vm = other ] && echo :5 ;;
screenshot) [ $vm = other ] && printf '\211PNG' >"$2" ;;
snapshot-list) [ $vm = other ] && printf ' Name   Creation Time               State\n---\n of-other   2026-01-01 10:00:00 +0000   running\n'; exit 0 ;;
snapshot-info) [ $vm = other ] || { echo "error: no snapshot with matching name" >&2; exit 1; } ;;
domjobabort) ;;
*) exit 1 ;;
esac
`

func TestVMWithANumberAsName(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(idFirst), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	vms, err := listVMs()
	if err != nil || len(vms) != 2 || vms[0].Name != "7" || vms[0].UUID != uuidOfSeven || vms[0].State != models.VMStopped || vms[1].UUID != uuidOfOther {
		t.Errorf("the inventory is %+v, %v", vms, err)
	}
	if addr, err := getVNCAddr("7"); err == nil {
		t.Errorf("the console of a VM that is off is at %s", addr)
	}
	if addr, err := getVNCAddr("other"); err != nil || addr != "127.0.0.1:5905" {
		t.Errorf("the console of the other VM: %s, %v", addr, err)
	}
	if _, err := captureVMScreenshot("7"); err == nil {
		t.Error("a screenshot of a VM that is off")
	}
	if snaps, err := listSnapshots("7"); err != nil || len(snaps) != 0 {
		t.Errorf("snapshots: %+v, %v", snaps, err)
	}
	if state, err := realVirshState("7"); err != nil || state != vmStateStopped {
		t.Errorf("state %v, %v", state, err)
	}
	if exists, err := realVirshSnapshotExists("7", "of-other"); err != nil || exists {
		t.Errorf("the snapshot of the other VM: %v, %v", exists, err)
	}
	if _, err := vmRef(t.Context(), "8"); err == nil {
		t.Error("a VM that does not exist was found")
	}
	_, err = resolveNativeCommandTarget(models.CommandRequest{Action: "DELETE_VM", VMUUID: uuidOfSeven, VMName: "7"})
	if err == nil || !strings.Contains(err.Error(), "rename the VM") {
		t.Errorf("a command: %v", err)
	}
	w := httptest.NewRecorder()
	handleCancelMigrate(w, httptest.NewRequest("POST", "/cancel-migrate?vm=7", nil))
	if log, _ := os.ReadFile(filepath.Join(dir, "virsh.log")); strings.Contains(string(log), "domjobabort other") || !strings.Contains(string(log), "domjobabort seven") {
		t.Errorf("a cancellation went to the other VM: %d %s", w.Code, w.Body)
	}
}

// Live migration does not need the names that ssh needs.
func TestLiveMigrationOfAVMWithASpaceInItsName(t *testing.T) {
	setLiveMigrateActive("m", "my vm", "198.51.100.2", true)
	defer setLiveMigrateActive("m", "my vm", "", false)
	if s := getMigStatus(); !s.Active || s.Phase != "live-migrate" || s.MigrationID != "m" {
		t.Errorf("the agent reports %+v", s)
	}
	f := newFakeHosts(t)
	f.addVM("src", "my vm", fakeUUID, "running", "qcow2", "guest data")
	f.write("job", "")
	w := httptest.NewRecorder()
	handleCancelMigrate(w, httptest.NewRequest("POST", "/cancel-migrate?vm=my+vm", nil))
	if _, err := os.Stat(filepath.Join(f.dir, "job")); w.Code != 200 || err == nil {
		t.Errorf("not cancelled: %d %s", w.Code, w.Body)
	}
}
