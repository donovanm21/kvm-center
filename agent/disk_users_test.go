package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The host has four VMs. The image files are empty, a stand-in for qemu-img
// knows what they refer to. It fails for a raw image, whose content the guest
// writes.
func usedDisksHost(t *testing.T) string {
	root, _ := storageFixture(t)
	for _, name := range []string{"template.img", "middle.qcow2", "clone.qcow2", "snapshot.qcow2", "plugged.raw", "old.raw", "cd.iso", "volume.raw", "vars.fd", "free.qcow2"} {
		writeFixture(t, filepath.Join(root, name), "")
	}
	if err := os.Symlink("clone.qcow2", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	domain := func(id string, disks ...string) string {
		return "<domain type='kvm'" + id + "><devices>" + strings.Join(disks, "") + "</devices></domain>"
	}
	disk := func(format, name, more string) string {
		return "<disk type='file' device='disk'><driver name='qemu' type='" + format + "'/><source file='" + root + "/" + name + "'/>" + more + "<target dev='vda'/></disk>"
	}
	backing := "<backingStore type='file'><format type='raw'/><source file='" + root + "/plugged.raw'/><backingStore/></backingStore>"
	virshAnswers(t, `"list --all --name") printf 'off clone\nrunning\nvolume\nbroken\n\n' ;;
"dumpxml off clone") cat <<'X'
`+strings.Replace(domain("", disk("qcow2", "clone.qcow2", "")), "<devices>", "<os><nvram>"+root+"/vars.fd</nvram></os><devices>", 1)+`
X
;;
"dumpxml running") cat <<'X'
`+domain(" id='3'", disk("qcow2", "snapshot.qcow2", backing))+`
X
;;
"dumpxml --inactive running") cat <<'X'
`+domain("", disk("raw", "old.raw", ""), "<disk type='file' device='cdrom'><source file='"+root+"/cd.iso'/></disk>")+`
X
;;
"dumpxml volume") cat <<'X'
`+domain("", "<disk type='volume' device='disk'><driver name='qemu' type='raw'/><source pool='default' volume='volume.raw'/></disk>")+`
X
;;
"vol-path --pool default volume.raw") echo "`+root+`/volume.raw" ;;
"dumpxml broken") cat <<'X'
`+domain("", disk("qcow2", "missing.qcow2", ""), "<disk type='block' device='disk'><driver name='qemu' type='raw'/><source dev='/dev/sdz'/></disk>")+`
X
;;`)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "qemu-img"), []byte(`#!/bin/sh
case "$*" in
"info -U -f qcow2 --output=json `+root+`/clone.qcow2") echo '{"format": "qcow2", "backing-filename": "middle.qcow2", "full-backing-filename": "`+root+`/middle.qcow2", "backing-filename-format": "qcow2"}' ;;
"info -U -f qcow2 --output=json `+root+`/middle.qcow2") echo '{"format": "qcow2", "full-backing-filename": "`+root+`/template.img", "backing-filename-format": "raw", "format-specific": {"type": "qcow2", "data": {"compat": "1.1"}}}' ;;
"info -U -f qcow2 --output=json `+root+`/snapshot.qcow2") echo '{"format": "qcow2"}' ;;
*) echo "not expected: $*" >>"$0.log"; exit 1 ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Cleanup(func() {
		if calls, _ := os.ReadFile(filepath.Join(bin, "qemu-img.log")); strings.Contains(string(calls), "raw") {
			t.Errorf("qemu-img: %s", calls)
		}
	})
	return root
}

func TestFilesOfVMsAreNotDeleted(t *testing.T) {
	root := usedDisksHost(t)
	for name, vm := range map[string]string{
		"clone.qcow2": "off clone", "middle.qcow2": "off clone", "template.img": "off clone", "vars.fd": "off clone", "link": "off clone",
		"snapshot.qcow2": "running", "plugged.raw": "running", "old.raw": "running", "cd.iso": "running",
		"volume.raw": "volume",
	} {
		w := storageDelete(filepath.Join(root, name))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "the VM "+vm+" uses this file") {
			t.Errorf("%s: status %d %s", name, w.Code, w.Body)
		}
		if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
			t.Errorf("%s is gone", name)
		}
	}
	if w := storageDelete(filepath.Join(root, "free.qcow2")); w.Code != http.StatusOK {
		t.Errorf("a file that no VM uses: status %d %s", w.Code, w.Body)
	}
}

func TestFileIsKeptWhenLibvirtDoesNotAnswer(t *testing.T) {
	root, _ := storageFixture(t)
	virshAnswers(t, "")
	path := filepath.Join(root, "a.img")
	writeFixture(t, path, "data")
	if w := storageDelete(path); w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "cannot check") {
		t.Errorf("status %d %s", w.Code, w.Body)
	}
	wantContent(t, path, "data")
}

func TestOfflineMigrationKeepsDisksOfOtherVMs(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.write("src/vms/twin/uuid", otherUUID)
		f.write("src/vms/twin/state", "shut off")
		f.write("src/vms/twin/xml", strings.NewReplacer(fakeUUID, otherUUID, "<name>web<", "<name>twin<").Replace(f.read("src/vms/web/xml")))
		if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), "the VM twin on this host also uses "+f.dir+"/src/images/web.qcow2") {
			t.Errorf("got %v", err)
		}
		f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
		if strings.Contains(f.read("log"), "src shutdown") {
			t.Error("the VM was stopped before its disks were checked")
		}
	})
}

// A clone made while the disk is copied needs the disk as well.
func TestOfflineMigrationKeepsDisksOfNewVMs(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.write("hook", `if [ "$host $cmd" = "dst autostart" ] || [ "$host $cmd" = "dst define" ]; then
  mkdir -p "$FAKE/src/vms/new"; echo `+otherUUID+` >"$FAKE/src/vms/new/uuid"; echo "shut off" >"$FAKE/src/vms/new/state"
  sed 's/`+fakeUUID+`/`+otherUUID+`/' "$FAKE/src/vms/web/xml" >"$FAKE/src/vms/new/xml"
fi
`)
		if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), "the VM new on this host also uses") {
			t.Errorf("got %v", err)
		}
		f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
		if left := f.read("dst/vms/web/uuid") + f.read("dst/images/web-vda.qcow2"); left != "" {
			t.Errorf("left on the destination: %s", left)
		}
	})
}
