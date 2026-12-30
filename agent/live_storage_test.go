package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"kvm-center/internal/models"
)

// The destination has the pools "nfs", the same folder as here, and "other",
// a folder of its own.
func TestLiveMigrationDoesNotCopySharedStorage(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"nfs", "local", "other-host", "nopool"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
D=` + dir + ` U2=22222222-2222-4222-8222-222222222222
if [ "$1" != -c ]; then case "$*" in "dumpxml web") cat $D/vm.xml ;; "domuuid web") echo ` + fakeUUID + ` ;; "vol-path --pool here vol.img") echo $D/nfs/vol.img ;;
  "vol-pool /dev/vg/"*) echo vg ;; "pool-refresh vg") : >$D/fresh ;; "vol-key /dev/vg/lun") [ -e $D/fresh ] && echo new-uuid || echo old-uuid ;; "vol-key /dev/vg/part") echo $2 ;; "vol-key "*) echo here-uuid ;;
  "vol-pool /dev/disk/by-id/wwn-2") echo san ;; "pool-refresh san") ;; "vol-pool "*) echo "error: failed to get vol '$2'" >&2; exit 1 ;; *) exit 1 ;; esac; exit; fi
shift 2
case "$*" in
"pool-list --name") printf 'nfs\nother\nvg\n\n' ;;
"pool-dumpxml nfs") echo "<pool type='netfs'><target><path>$D/nfs</path></target></pool>" ;;
"pool-dumpxml other") echo "<pool type='dir'><target><path>$D/local</path></target></pool>" ;;
"pool-refresh nfs"|"pool-refresh other") ;;
"list --all --uuid") echo $U2 ;;
"dumpxml $U2"|"dumpxml --inactive $U2") echo "<domain><name>unrelated</name><devices><disk type='file' device='disk'><source file='$D/nfs/a.img'/></disk></devices></domain>" ;;
"pool-dumpxml vg") echo "<pool type='logical'><target><path>/dev/vg</path></target></pool>" ;;
"vol-info --pool vg missing") echo "error: failed to get vol '$4'" >&2; exit 1 ;;
"vol-info --pool vg "*|"pool-refresh vg") ;;
"vol-pool /dev/vg/"*) echo vg ;;
"vol-pool "*) echo "error: failed to get vol '$2'" >&2; exit 1 ;;
"vol-key /dev/vg/lun") echo new-uuid ;;
"vol-key /dev/vg/part") echo $2 ;;
"vol-key "*) echo there-uuid ;;
"vol-info --pool other "*) echo "error: failed to get vol '$4'" >&2; exit 1 ;;
"vol-dumpxml "*) exit 1 ;;
"vol-create-as nfs "*" 1 --format raw") [ ! -e $D/refuse ] || { echo "error: cannot create: Permission denied" >&2; exit 1; }; : >$D/nfs/$3 ;;
"vol-create-as other "*" 1 --format raw") : >$D/other-host/$3 ;;
"vol-delete --pool nfs "*) rm $D/nfs/$4 ;;
"vol-delete --pool other "*) rm $D/other-host/$4 ;;
*) echo "error: unexpected $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	call := statfs
	t.Cleanup(func() { statfs = call })
	statfs = func(path string, st *syscall.Statfs_t) error {
		*st = syscall.Statfs_t{Type: 0x9123683e} // btrfs, does not fit into 31 bits
		if !strings.HasSuffix(path, "/local") {
			st.Type = 0x6969
		}
		return nil
	}
	disk := func(dev, file string) string {
		return "<disk type='file' device='disk'><source file='" + dir + "/" + file + "'/><target dev='" + dev + "'/></disk>"
	}
	device := func(dev, path string) string {
		return "<disk type='block' device='disk'><source dev='" + path + "'/><target dev='" + dev + "'/></disk>"
	}
	const other = "<disk type='file' device='cdrom'><target dev='sda'/></disk>"
	for _, c := range []struct{ name, disks, refuse, args, message string }{
		{"local", disk("vda", "local/a.img"), "", "--copy-storage-all --", "the old disk files are still on the source host"},
		{"shared", disk("vda", "nfs/a.img") + disk("vdb", "nfs/b.img"), "", "--verbose --", "were not copied"},
		{"both", disk("vda", "nfs/a.img") + disk("vdb", "local/b.img") + disk("vdc", "local/c.img"), "", "--copy-storage-all --migrate-disks vdb,vdc --", "were not copied, and the old files of the others"},
		{"volume of a pool", "<disk type='volume' device='disk'><source pool='here' volume='vol.img'/><target dev='vda'/></disk>", "", "--verbose --", "were not copied"},
		{"rbd", "<disk type='network' device='disk'><source protocol='rbd' name='a/b'/><target dev='vda'/></disk>", "", "--verbose --", "were not copied"},
		{"LVM", device("vda", "/dev/vg/a"), "", "--copy-storage-all --", "completed"},
		{"LVM, no such volume there", device("vda", "/dev/vg/missing"), "", "--copy-storage-all --", "completed"},
		{"shared LVM, made anew", device("vda", "/dev/vg/lun"), "", "--verbose --", "were not copied"},
		{"shared LVM and local", device("vda", "/dev/vg/lun") + disk("vdb", "local/b.img"), "", "--copy-storage-all --migrate-disks vdb --", "were not copied, and the old files of the others"},
		{"device without an ID", device("vda", "/dev/vg/part"), "", "", "no ID on the device"},
		{"device in no pool", device("vda", "/dev/disk/by-id/wwn-1"), "", "", "in no active storage pool of this host. If both hosts share it, turn off copying the storage"},
		{"device in no pool there", device("vda", "/dev/disk/by-id/wwn-2"), "", "", "in no active storage pool of the destination"},
		{"NFS, no pool there", disk("vda", "nopool/a.img"), "", "", "no active storage pool for " + dir + "/nopool"},
		{"NFS, unknown", disk("vda", "nfs/a.img"), "yes", "", "Permission denied"},
	} {
		if err := os.WriteFile(filepath.Join(dir, "vm.xml"), []byte("<domain><devices>"+c.disks+other+"</devices></domain>"), 0o600); err != nil {
			t.Fatal(err)
		}
		if c.refuse != "" {
			if err := os.WriteFile(filepath.Join(dir, "refuse"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := ""
		w := httptest.NewRecorder()
		handleMigrateWithChecks(w, models.CommandRequest{Action: "MIGRATE", Params: map[string]string{"destination": "192.0.2.20", "copy_storage": "true"}}, "web",
			func(context.Context, string) (string, error) { return "running", nil },
			func(string, string) error { return nil },
			func(args []string, _, _, _ string) ([]byte, error) { got = strings.Join(args, " "); return nil, nil })
		if !strings.Contains(got, c.args) || (c.args == "") != (got == "") || !strings.Contains(w.Body.String(), c.message) {
			t.Errorf("%s: %q, %s", c.name, got, w.Body)
		}
		if strings.Contains(c.args, "--verbose --") && strings.Contains(w.Body.String(), "still on the source host") {
			t.Errorf("%s: calls the only copy an old file: %s", c.name, w.Body)
		}
	}
	for _, d := range []string{"nfs", "other-host"} {
		if left, _ := os.ReadDir(filepath.Join(dir, d)); len(left) != 0 {
			t.Errorf("left behind in %s: %v", d, left)
		}
	}
}

// libvirt writes into a file that the destination has already.
func TestLiveMigrationDoesNotOverwriteTheDiskOfAnotherVM(t *testing.T) {
	const own, other = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	dir := t.TempDir()
	script := `#!/bin/sh
D=` + dir + `
if [ "$1" != -c ]; then case "$*" in "dumpxml web") cat $D/vm.xml ;; "domuuid web") echo ` + own + ` ;; "vol-pool /dev/vg/web") echo vg ;; "vol-key /dev/vg/web") echo here-uuid ;; esac; exit; fi
shift 2
case "$*" in
"pool-list --name") printf 'images\nvg\n\n' ;;
"pool-dumpxml images") echo "<pool type='dir'><target><path>/images</path></target></pool>" ;;
"pool-dumpxml vg") echo "<pool type='logical'><target><path>/dev/vg</path></target></pool>" ;;
"pool-refresh "*) [ ! -e $D/busy ] || { echo "error: pool has asynchronous jobs running" >&2; exit 1; } ;;
"vol-create-as images "*|"vol-delete --pool images "*) ;;
"vol-info --pool images web.img"|"vol-info --pool vg web") [ -e $D/exists ] && [ ! -e $D/busy ] || { echo "error: failed to get vol '$4'" >&2; exit 1; } ;;
"list --all --uuid") cat $D/uuids ;;
"dominfo ` + own + `") echo "Managed save:   no" ;;
"dumpxml ` + other + `") cat $D/other.xml ;;
"dumpxml --inactive ` + other + `") cat $D/other.xml ;;
"vol-path --pool images web.img") echo /images/web.img ;;
"vol-pool /dev/vg/web") echo vg ;;
"vol-key /dev/vg/web") echo there-uuid ;;
"vol-dumpxml /images/overlay.qcow2") echo "<volume><backingStore><path>/images/middle.qcow2</path></backingStore></volume>" ;;
"vol-dumpxml /images/middle.qcow2") echo "<volume><backingStore><path>/images/web.img</path></backingStore></volume>" ;;
*) echo "error: unexpected $*" >&2; exit 1 ;;
esac
`
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("virsh", script)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	const file, lv = "<disk type='file' device='disk'><source file='/images/web.img'/><target dev='vda'/></disk>", "<disk type='block' device='disk'><source dev='/dev/vg/web'/><target dev='vda'/></disk>"
	for _, c := range []struct {
		name, disk, uuids, used string
		exists, busy, refused   bool
	}{
		{"nothing there", file, other, file, false, false, false},
		{"disk of another VM", file, other, file, true, false, true},
		{"volume of another VM", file, other, "<disk type='volume' device='disk'><source pool='images' volume='web.img'/></disk>", true, false, true},
		{"logical volume of another VM", lv, other, lv, true, false, true},
		{"base of the disk of another VM", file, other, "<disk type='file' device='disk'><source file='/images/overlay.qcow2'/></disk>", true, false, true},
		{"pool could not be refreshed", file, other, file, true, true, true},
		{"left there by an earlier migration", file, other, "<disk type='file' device='disk'><source file='/images/x.img'/></disk>", true, false, false},
		{"with the old definition", file, own, "", true, false, false},
		{"VMs cannot be listed", file, "33333333-3333-4333-8333-333333333333", "", true, false, true},
	} {
		write("vm.xml", "<domain><uuid>"+own+"</uuid><devices>"+c.disk+"</devices></domain>")
		write("uuids", c.uuids+"\n\n")
		write("other.xml", "<domain><name>db</name><devices>"+c.used+"</devices></domain>")
		for name, on := range map[string]bool{"exists": c.exists, "busy": c.busy} {
			if on {
				write(name, "")
			} else {
				os.Remove(filepath.Join(dir, name))
			}
		}
		migrated := false
		w := httptest.NewRecorder()
		handleMigrateWithChecks(w, models.CommandRequest{Action: "MIGRATE", Params: map[string]string{"destination": "192.0.2.20", "copy_storage": "true"}}, "web",
			func(context.Context, string) (string, error) { return "running", nil },
			func(string, string) error { return nil },
			func([]string, string, string, string) ([]byte, error) { migrated = true; return nil, nil })
		if migrated == c.refused || c.refused && c.uuids == other && !strings.Contains(w.Body.String(), "the VM db uses the file") {
			t.Errorf("%s: %s", c.name, w.Body)
		}
	}
}
