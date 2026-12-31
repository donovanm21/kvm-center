package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// Stand-ins for the commands that an offline migration runs. They act on two
// hosts that are plain directories, and are strict where the real tools are:
// a VM starts only if every disk exists in the format its definition states.
const (
	fakeVirsh = `#!/bin/sh
host=${FAKE_HOST:-src}
if [ "$1" = -c ]; then case $2 in qemu+*) host=dst ;; esac; shift 2; fi
echo "$host $*" >>"$FAKE/log"
vms=$FAKE/$host/vms; cmd=$1; shift
[ -e "$FAKE/hook" ] && . "$FAKE/hook"
case $cmd in destroy|undefine|dominfo|dumpxml|autostart) eval "id=\${$#}"; for v in "$vms"/*; do [ "$(cat "$v/uuid" 2>/dev/null)" = "$1" ] && { shift; set -- "$(basename "$v")" "$@"; break; }; [ $cmd = dumpxml ] && [ "$(cat "$v/uuid" 2>/dev/null)" = "$id" ] && { set -- "$(basename "$v")"; break; }; done ;; esac
last() { for a; do :; done; echo "$a"; }
known() { [ -d "$vms/$1" ] || { echo "error: failed to get domain '$1'" >&2; exit 1; }; }
case $cmd in
domstate) known "$1"; cat "$vms/$1/state" ;;
dumpxml) n=$(last "$@"); known "$n"; case "$*" in *--security-info*) cat "$vms/$n/xml" ;; *) sed "s/ passwd='[^']*'//" "$vms/$n/xml" ;; esac ;;
shutdown|destroy) known "$1"; echo "shut off" >"$vms/$1/state" ;;
start)
  state=running; [ "$1" = --paused ] && { state=paused; shift; }
  known "$1"
  [ "$host" = dst ] && [ -e "$FAKE/bin/unstartable" ] && { echo "error: cannot start" >&2; exit 1; }
  tr '\n' ' ' <"$vms/$1/xml" | sed 's/<disk /\n&/g' | grep "^<disk .*device='disk'" >"$FAKE/disks"
  while read -r disk; do
    file=$(echo "$disk" | sed -n "s/.*<source file='\([^']*\)'.*/\1/p" | sed 's/&amp;/\&/g')
    type=$(echo "$disk" | sed -n "s/.*<driver [^>]*type='\([^']*\)'.*/\1/p")
    [ -f "$file" ] || { echo "error: Cannot access storage file '$file'" >&2; exit 1; }
    [ "$(head -c 3 "$file")" = QFI ] && real=qcow2 || real=raw
    [ "$real" = "$type" ] || { echo "error: $file is $real, not $type" >&2; exit 1; }
  done <"$FAKE/disks"
  iso=$(tr '\n' ' ' <"$vms/$1/xml" | sed 's/<disk /\n&/g' | grep "device='cdrom'" | grep -v "startupPolicy='optional'" | sed -n "s/.*<source file='\([^']*\)'.*/\1/p")
  [ -z "$iso" ] || [ -f "$iso" ] || { echo "error: Cannot access storage file '$iso': No such file or directory" >&2; exit 1; }
  nvram=$(sed -n "s/.*<nvram[^>]*>\\([^<]*\\)<.*/\\1/p" "$vms/$1/xml")
  [ -z "$nvram" ] || [ -f "$nvram" ] || echo "empty from the template" >"$nvram"
  echo "$1 $state" >>"$FAKE/$host/started"; echo "$state" >"$vms/$1/state" ;;
define)
  cat "$1" >"$FAKE/define.xml"
  n=$(sed -n 's/.*<name>\(.*\)<\/name>.*/\1/p' "$FAKE/define.xml"); u=$(sed -n 's/.*<uuid>\(.*\)<\/uuid>.*/\1/p' "$FAKE/define.xml")
  if [ -d "$vms/$n" ] && [ "$(cat "$vms/$n/uuid")" != "$u" ]; then echo "error: domain '$n' already exists" >&2; exit 1; fi
  mkdir -p "$vms/$n"; cp "$FAKE/define.xml" "$vms/$n/xml"; echo "$u" >"$vms/$n/uuid"; echo "shut off" >"$vms/$n/state" ;;
undefine)
  known "$1"; nvram=$(sed -n "s/.*<nvram[^>]*>\\([^<]*\\)<.*/\\1/p" "$vms/$1/xml")
  [ -z "$nvram" ] || case "$*" in *--nvram*) rm -f "$nvram" ;; *) echo "error: cannot undefine domain with nvram" >&2; exit 1 ;; esac
  [ ! -e "$vms/$1/checkpoints" ] || case "$*" in *--checkpoints-metadata*) ;; *) echo "error: Requested operation is not valid: cannot delete inactive domain with 1 checkpoints" >&2; exit 1 ;; esac
  rm -r "$vms/$1" ;;
dominfo) known "$1"; echo "Name:           $1"; echo "Autostart:      $([ -e "$vms/$1/autostart" ] && echo enable || echo disable)"; echo "Autostart Once: enable"; echo "Managed save:   $([ -e "$vms/$1/saved" ] && echo yes || echo no)" ;;
autostart)
  known "$1"
  case "$2" in
    --disable) rm -f "$vms/$1/autostart" ;;
    "") : >"$vms/$1/autostart" ;;
    *) exit 1 ;;
  esac ;;
snapshot-list) n=$(last "$@"); known "$n"; cat "$vms/$n/snapshots" 2>/dev/null; echo ;;
list) for v in "$vms"/*; do
    [ -d "$v" ] || continue
    case "$*" in *--all*) ;; *) [ "$(cat "$v/state")" = "shut off" ] && continue ;; esac
    case "$*" in *--uuid*) cat "$v/uuid" ;; *) basename "$v" ;; esac
  done ;;
domuuid) known "$1"; cat "$vms/$1/uuid" ;;
domjobabort) [ "$1" = -- ] && shift; known "$1"; [ -e "$FAKE/job" ] || { echo "error: Requested operation is not valid: no job is active on the domain" >&2; exit 1; }; rm "$FAKE/job" ;;
domname) for v in "$vms"/*; do [ "$(cat "$v/uuid" 2>/dev/null)" = "$1" ] && basename "$v" && exit 0; done; echo "error: failed to get domain" >&2; exit 1 ;;
capabilities) echo "<capabilities><host><uuid>$(cat "$FAKE/$host/id")</uuid></host></capabilities>" ;;
pool-list) echo default ;;
pool-info) echo "Name:           $1"; echo "State:          $(cat "$FAKE/$host/pool-state" 2>/dev/null || echo running)" ;;
pool-refresh) ;;
pool-dumpxml) echo "<pool><target><path>$FAKE/$host/images</path></target></pool>" ;;
vol-create-as) [ -e "$FAKE/$host/pool-state" ] && { echo "error: Failed to create vol $2" >&2; echo "error: Requested operation is not valid: storage pool '$1' is not active" >&2; exit 1; }
  [ -e "$FAKE/$host/images/$2" ] && { echo "error: storage volume '$2' exists already" >&2; exit 1; }; : >"$FAKE/$host/images/$2" ;;
vol-info) [ -e "$FAKE/$host/images/$3" ] || { echo "error: failed to get vol '$3'" >&2; exit 1; } ;;
vol-delete) rm "$FAKE/$host/images/$3" ;;
vol-upload) cat "$4" >"$FAKE/$host/images/$3"; echo "$3" >>"$FAKE/uploads-ended" ;;
*) echo "unexpected virsh $cmd" >&2; exit 1 ;;
esac
`
	fakeQemuImg = `#!/bin/sh
echo "$*" >>"$FAKE/qemu-img"
cmd=$1; for a; do src=$dst; dst=$a; done
case $cmd in
info) echo '{"virtual-size": 1048576}' ;;
convert)
  case "$*" in *"-O raw"*) raw=1 ;; esac
  data=$(sed 's/^QFI//' "$src") || exit 1
  if [ -n "$raw" ]; then echo "$data" >"$dst"; else echo "QFI$data" >"$dst"; fi
  case "$*" in *"-c -O"*) stat -c '%a' "$(dirname "$dst")" "$dst" >>"$FAKE/copy-modes"; echo "$dst" >>"$FAKE/copies" ;; esac ;;
esac
`
	fakeSSH = `#!/bin/sh
for a; do cmd=$a; done
FAKE_HOST=dst exec sh -c "$cmd"
`
	fakeSync = `#!/bin/sh
[ -e "$FAKE/unsynced" ] && { echo "sync: error syncing '$1': Input/output error" >&2; exit 1; }
for a; do [ "$a" = -f ] || [ -e "$a" ] || { echo "sync: error opening '$a': No such file or directory" >&2; exit 1; }; done
echo "$FAKE_HOST sync $*" >>"$FAKE/log"
`
	fakeSCP = `#!/bin/sh
for a; do from=$to; to=$a; done
host=dst cmd=scp
[ -e "$FAKE/hook" ] && . "$FAKE/hook"
cat "$from" >"${to#*:}"
`
	fakeUUID = "11111111-1111-4111-8111-111111111111"
)

type fakeHosts struct {
	t   *testing.T
	dir string
}

func newFakeHosts(t *testing.T) fakeHosts {
	t.Helper()
	f := fakeHosts{t, t.TempDir()}
	bin := filepath.Join(f.dir, "bin")
	for name, script := range map[string]string{"virsh": fakeVirsh, "qemu-img": fakeQemuImg, "ssh": fakeSSH, "scp": fakeSCP, "sync": fakeSync} {
		f.write("bin/"+name, script)
		if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, host := range []string{"src", "dst"} {
		f.write(host+"/id", host)
		for _, d := range []string{"vms", "images"} {
			if err := os.MkdirAll(filepath.Join(f.dir, host, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("FAKE", f.dir)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	poll, images, work, wait, config := migrationPoll, imageDir, migrationWorkDir, rollbackWait, libvirtConfigDir
	migrationPoll, imageDir, migrationWorkDir, rollbackWait = time.Millisecond, filepath.Join(f.dir, "dst/images"), t.TempDir(), 100*time.Millisecond
	libvirtConfigDir = filepath.Join(f.dir, "dst/vms")
	t.Cleanup(func() {
		migrationPoll, imageDir, migrationWorkDir, rollbackWait, libvirtConfigDir = poll, images, work, wait, config
	})
	return f
}

func (f fakeHosts) write(name, data string) {
	f.t.Helper()
	path := filepath.Join(f.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// read returns "" for a file that does not exist.
func (f fakeHosts) read(name string) string {
	raw, _ := os.ReadFile(filepath.Join(f.dir, name))
	return strings.TrimSpace(string(raw))
}

// addVM defines a VM with one disk in the host's image folder.
func (f fakeHosts) addVM(host, name, uuid, state, format, data string) {
	disk := host + "/images/" + name + "." + format
	if format == "qcow2" {
		data = "QFI" + data
	}
	f.write(disk, data)
	f.write(host+"/vms/"+name+"/uuid", uuid)
	f.write(host+"/vms/"+name+"/state", state)
	f.write(host+"/vms/"+name+"/xml", `<domain type='kvm'>
  <name>`+name+`</name>
  <uuid>`+uuid+`</uuid>
  <devices>
    <disk type='file' device='disk'>
      <driver name='qemu' type='`+format+`'/>
      <source file='`+filepath.Join(f.dir, disk)+`'/>
      <target dev='vda' bus='virtio'/>
    </disk>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <target dev='sda' bus='sata'/>
    </disk>
  </devices>
</domain>
`)
}

// eachTransport runs a test for both ways to move an offline VM.
func eachTransport(t *testing.T, test func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error)) {
	t.Run("tls", func(t *testing.T) {
		f := newFakeHosts(t)
		test(t, f, func(o MTLSOptions) error {
			return offlineMigrateMTLS(context.Background(), "web", "198.51.100.2", f.withAgent(o))
		})
	})
	t.Run("ssh", func(t *testing.T) {
		test(t, newFakeHosts(t), func(o MTLSOptions) error {
			return offlineMigrate(context.Background(), "web", "198.51.100.2", false, o)
		})
	})
}

func TestOfflineMigrationMovesTheVM(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := f.read("dst/images/web-vda.qcow2"); got != "QFIguest data" {
			t.Errorf("disk on the destination: %q", got)
		}
		if got := f.read("dst/vms/web/state"); got != "running" {
			t.Errorf("state on the destination: %q", got)
		}
		if f.read("src/vms/web/uuid") != "" || f.read("src/images/web.qcow2") != "" {
			t.Error("the source was not cleaned up")
		}
	})
}

func TestOfflineMigrationKeepsItsDiskCopyPrivate(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		leftover := filepath.Join(migrationWorkDir, "kvmc-migrate-1")
		if err := os.Mkdir(leftover, 0o700); err != nil {
			t.Fatal(err)
		}
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		if modes := strings.Fields(f.read("copy-modes")); len(modes) != 2 || modes[0] != "700" {
			t.Errorf("mode of the folder and the copy: %v", modes)
		}
		path := f.read("copies")
		if filepath.Dir(path) == "/tmp" {
			t.Errorf("predictable path %s", path)
		}
		if left, err := os.ReadDir(migrationWorkDir); err != nil || len(left) != 0 {
			t.Errorf("left behind: %v, %v", left, err)
		}
		if _, err := os.Stat("/tmp/web-define.xml"); !os.IsNotExist(err) {
			t.Error("the VM definition was written to /tmp")
		}
	})
}

func TestOfflineMigrationStatesTheDiskFormat(t *testing.T) {
	for _, format := range []string{"raw", "qcow2"} {
		eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
			f.addVM("src", "web", fakeUUID, "running", format, "guest data")
			_ = migrate(MTLSOptions{})
			calls := strings.Split(f.read("qemu-img"), "\n")
			for _, call := range calls {
				if !strings.Contains(call+" ", " -f "+format+" ") {
					t.Errorf("format left to qemu-img: %s", call)
				}
			}
			if !strings.HasPrefix(calls[0], "convert") {
				t.Errorf("no conversion: %v", calls)
			}
		})
	}
}

const otherUUID = "22222222-2222-4222-8222-222222222222"

// untouched fails the test if the VM is not as addVM left it.
func (f fakeHosts) untouched(host, name, uuid, state, format, data string) {
	f.t.Helper()
	if format == "qcow2" {
		data = "QFI" + data
	}
	for file, want := range map[string]string{
		"/vms/" + name + "/uuid": uuid, "/vms/" + name + "/state": state, "/images/" + name + "." + format: data,
	} {
		if got := f.read(host + file); got != want {
			f.t.Errorf("%s%s is %q, want %q", host, file, got, want)
		}
	}
}

func TestOfflineMigrationNeverTouchesAnotherVM(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.addVM("dst", "web", otherUUID, "shut off", "qcow2", "other VM")
		f.write("dst/images/web-vda.qcow2", "QFIdisk of the other VM")
		if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), "another VM") {
			t.Errorf("name already in use: %v", err)
		}
		f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.untouched("dst", "web", otherUUID, "shut off", "qcow2", "other VM")
		if got := f.read("dst/images/web-vda.qcow2"); got != "QFIdisk of the other VM" {
			t.Errorf("the other VM's disk is now %q", got)
		}
		if strings.Contains(f.read("log"), "src shutdown") {
			t.Error("the VM was stopped before the destination was checked")
		}
	})
}

func TestOfflineMigrationKeepsExistingFiles(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.write("dst/images/web-vda.qcow2", "QFIsomeone's file")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := f.read("dst/images/web-vda.qcow2"); got != "QFIsomeone's file" {
			t.Errorf("the existing file is now %q", got)
		}
		if got := f.read("dst/images/web-vda-2.qcow2"); got != "QFIguest data" {
			t.Errorf("migrated disk: %q", got)
		}
	})
}

func TestOfflineMigrationToTheSameHostIsRefused(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
		if err := os.RemoveAll(filepath.Join(f.dir, "dst")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("src", filepath.Join(f.dir, "dst")); err != nil {
			t.Fatal(err)
		}
		if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), "same host") {
			t.Errorf("got %v", err)
		}
		f.untouched("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
	})
}

func TestOfflineMigrationKeepsAStoppedVMStopped(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		// Started paused as proof that it can run, then stopped again.
		if got := f.read("dst/started"); got != "web paused" {
			t.Errorf("started on the destination as %q", got)
		}
		if got := f.read("dst/vms/web/state"); got != "shut off" {
			t.Errorf("state on the destination: %q", got)
		}
		if f.read("src/vms/web/uuid") != "" || f.read("src/images/web.qcow2") != "" {
			t.Error("the source was not cleaned up")
		}
	})
}

func TestOfflineMigrationRollbackRestoresTheState(t *testing.T) {
	for _, state := range []string{"running", "shut off"} {
		t.Run(state, func(t *testing.T) {
			eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
				f.addVM("src", "web", fakeUUID, state, "qcow2", "guest data")
				f.write("bin/unstartable", "")
				if err := migrate(MTLSOptions{}); err == nil {
					t.Fatal("a VM that cannot start on the destination was accepted")
				}
				f.untouched("src", "web", fakeUUID, state, "qcow2", "guest data")
				if left, _ := os.ReadDir(filepath.Join(f.dir, "dst/images")); len(left) != 0 || f.read("dst/vms/web/uuid") != "" {
					t.Errorf("left on the destination: %v, VM %q", left, f.read("dst/vms/web/uuid"))
				}
			})
		})
	}
}

func TestOfflineMigrationRefusesWhatItCannotMove(t *testing.T) {
	const file = "type='file' device='disk'"
	for label, c := range map[string]struct{ state, from, to, want string }{
		"paused VM":                {"paused", "", "", "paused"},
		"block device":             {"running", file, "type='block' device='disk'", "not an image file"},
		"no disk at all":           {"running", file, "type='file' device='cdrom'", "no disk"},
		"PCI device":               {"running", "</devices>", "<hostdev mode='subsystem' type='pci' managed='yes'><source><address domain='0x0000' bus='0x05' slot='0x00' function='0x0'/></source></hostdev></devices>", "passthrough"},
		"network card of the host": {"shut off", "</devices>", "<interface type='hostdev' managed='yes'><source><address type='pci' domain='0x0000' bus='0x05' slot='0x00' function='0x1'/></source></interface></devices>", "passthrough"},
	} {
		t.Run(label, func(t *testing.T) {
			eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
				f.addVM("src", "web", fakeUUID, c.state, "qcow2", "guest data")
				if c.from != "" {
					f.write("src/vms/web/xml", strings.Replace(f.read("src/vms/web/xml"), c.from, c.to, 1))
				}
				if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("got %v", err)
				}
				f.untouched("src", "web", fakeUUID, c.state, "qcow2", "guest data")
				if log := f.read("log"); strings.Contains(log, "src shutdown") || strings.Contains(log, "dst define") {
					t.Errorf("something was changed:\n%s", log)
				}
			})
		})
	}
}

func TestOfflineMigrationOfARawDisk(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "raw", "guest data")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		xml := f.read("dst/vms/web/xml")
		if strings.Count(xml, "type='qcow2'") != 1 || strings.Count(xml, "type='raw'") != 1 {
			t.Errorf("only the disk becomes qcow2, not the CD drive:\n%s", xml)
		}
		if got := f.read("dst/images/web-vda.qcow2"); got != "QFIguest data" {
			t.Errorf("disk on the destination: %q", got)
		}
	})
	t.Run("kept raw", func(t *testing.T) {
		f := newFakeHosts(t)
		f.addVM("src", "web", fakeUUID, "running", "raw", "guest data")
		if err := offlineMigrate(context.Background(), "web", "198.51.100.2", true, MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := f.read("dst/images/web-vda.img"); got != "guest data" {
			t.Errorf("disk on the destination: %q", got)
		}
		if left, _ := os.ReadDir(filepath.Join(f.dir, "dst/images")); len(left) != 1 {
			t.Errorf("files on the destination: %v", left)
		}
	})
}

func TestOfflineMigrationUnderANewName(t *testing.T) {
	const pool = "default"
	f := newFakeHosts(t)
	f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	f.addVM("dst", "web", otherUUID, "running", "qcow2", "other VM")
	f.write("dst/images/web-vda.qcow2", "QFIdisk of the other VM")
	if err := offlineMigrateMTLS(context.Background(), "web", "198.51.100.2", f.withAgent(MTLSOptions{NewVMName: "web2", TargetPool: pool})); err != nil {
		t.Fatal(err)
	}
	f.untouched("dst", "web", otherUUID, "running", "qcow2", "other VM")
	if f.read("dst/images/web-vda.qcow2") != "QFIdisk of the other VM" || f.read("dst/images/web2-vda.qcow2") != "QFIguest data" ||
		f.read("dst/vms/web2/uuid") != fakeUUID || f.read("dst/vms/web2/state") != "running" {
		t.Error("the renamed VM did not arrive beside the other one")
	}

	// The SSH path cannot rename, and says so before it does anything.
	f = newFakeHosts(t)
	f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	for _, o := range []MTLSOptions{{NewVMName: "web2"}, {RegenerateMAC: true}} {
		if err := offlineMigrate(context.Background(), "web", "198.51.100.2", false, o); err == nil || !strings.Contains(err.Error(), "mTLS") {
			t.Errorf("%+v: %v", o, err)
		}
	}
	f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
	if err := offlineMigrate(context.Background(), "web", "198.51.100.2", false, MTLSOptions{TargetPool: pool}); err != nil {
		t.Errorf("pool that this path does write to: %v", err)
	}
}

// Cancelling at any virsh command leaves the source as it was and nothing on
// the destination.
func TestOfflineMigrationCancelled(t *testing.T) {
	for _, step := range []string{"src shutdown", "dst vol-upload", "dst define", "dst start"} {
		for _, state := range []string{"running", "shut off"} {
			t.Run(step+"/"+state, func(t *testing.T) {
				f := newFakeHosts(t)
				f.addVM("src", "web", fakeUUID, state, "qcow2", "guest data")
				if state == "shut off" && step == "src shutdown" {
					t.Skip("nothing to shut down")
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				// The command waits until the test has cancelled the migration.
				f.write("hook", `if [ "$host $cmd" = "`+step+`" ] && [ ! -e "$FAKE/cancelled" ]; then
: >"$FAKE/reached"; while [ ! -e "$FAKE/cancelled" ]; do sleep 0.01; done; fi
`)
				go func() {
					for i := 0; i < 1000; i++ {
						if _, err := os.Stat(filepath.Join(f.dir, "reached")); err == nil {
							break
						}
						time.Sleep(5 * time.Millisecond)
					}
					cancel()
					_ = os.WriteFile(filepath.Join(f.dir, "cancelled"), nil, 0o600)
				}()
				if err := offlineMigrateMTLS(ctx, "web", "198.51.100.2", f.withAgent(MTLSOptions{})); err == nil {
					t.Fatal("a cancelled migration was completed")
				}
				// Killing virsh in the middle of a stream can stop the libvirtd there.
				if step == "dst vol-upload" && f.read("uploads-ended") == "" {
					t.Error("virsh was killed during the upload")
				}
				f.untouched("src", "web", fakeUUID, state, "qcow2", "guest data")
				if left, _ := os.ReadDir(filepath.Join(f.dir, "dst/images")); len(left) != 0 || f.read("dst/vms/web/uuid") != "" {
					t.Errorf("left on the destination: %v, VM %q", left, f.read("dst/vms/web/uuid"))
				}
			})
		}
	}
}

// A destination that refuses the connection was reported as one without pools.
func TestOfflineMigrationToAnUnreachableDestination(t *testing.T) {
	const refused = "unable to connect to server at '198.51.100.2:16514': Connection refused"
	f := newFakeHosts(t)
	f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	f.write("hook", `[ "$host" = dst ] && { echo "error: failed to connect to the hypervisor" >&2; echo "error: `+refused+`" >&2; exit 1; }`)
	err := offlineMigrateMTLS(context.Background(), "web", "198.51.100.2", MTLSOptions{})
	if err == nil || !strings.Contains(err.Error(), refused) || strings.Contains(err.Error(), "no active storage pools") {
		t.Errorf("error: %v", err)
	}
	f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")

	f.write("hook", `[ "$host $cmd" = "dst pool-list" ] && { echo; exit 0; }`)
	if err := offlineMigrateMTLS(context.Background(), "web", "198.51.100.2", MTLSOptions{}); err == nil || !strings.Contains(err.Error(), "no active storage pools") {
		t.Errorf("a destination without pools: %v", err)
	}
}

// virsh pool-info also succeeds for a pool that takes no volumes.
func TestOfflineMigrationToAnInactivePool(t *testing.T) {
	f := newFakeHosts(t)
	f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	f.write("dst/pool-state", "inactive")
	err := offlineMigrateMTLS(context.Background(), "web", "198.51.100.2", MTLSOptions{TargetPool: "default"})
	if err == nil || !strings.Contains(err.Error(), `storage pool "default" on 198.51.100.2 is inactive`) {
		t.Errorf("error: %v", err)
	}
	f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
}

func TestOfflineMigrationWhenTheDestinationKnowsTheVM(t *testing.T) {
	for state, allowed := range map[string]bool{"shut off": true, "running": false} {
		t.Run(state, func(t *testing.T) {
			eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
				f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
				f.addVM("dst", "web", fakeUUID, state, "qcow2", "leftover")
				err := migrate(MTLSOptions{})
				if (err == nil) != allowed {
					t.Fatalf("got %v", err)
				}
				if got := f.read("dst/images/web.qcow2"); got != "QFIleftover" {
					t.Errorf("leftover disk is now %q", got)
				}
				if !allowed {
					f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
				}
			})
		})
	}
}

// A VM keeps the ISO that it was installed from.
func TestOfflineMigrationWithAnISOTheDestinationLacks(t *testing.T) {
	for _, state := range []string{"running", "shut off"} {
		t.Run(state, func(t *testing.T) {
			eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
				f.addVM("src", "web", fakeUUID, state, "qcow2", "guest data")
				f.change("src", "web", "<target dev='sda'", "<source file='/only/on/the/source.iso'/>\n      <target dev='sda'")
				if err := migrate(MTLSOptions{}); err != nil {
					t.Fatal(err)
				}
				if got := f.read("dst/vms/web/xml"); !strings.Contains(got, "file='/only/on/the/source.iso'") || f.read("dst/vms/web/state") != state {
					t.Errorf("%s:\n%s", f.read("dst/vms/web/state"), got)
				}
			})
		})
	}
}

func TestAllowMissingMedia(t *testing.T) {
	const in = `<disk type='file' device='disk'><source file='/a.qcow2'/></disk>
<disk type='file' device='cdrom'>
  <source file="/b.iso" index='1'/>
</disk>
<disk type='file' device='floppy'><source file='/c.img' startupPolicy='mandatory'/></disk>
<disk type='network' device='cdrom'><source protocol='http' name='d.iso'/></disk>
<disk type='file' device='cdrom'><driver name='qemu'/></disk>`
	want := strings.Replace(in, `<source file="/b.iso"`, `<source startupPolicy='optional' file="/b.iso"`, 1)
	if got := allowMissingMedia(in); got != want {
		t.Errorf("got\n%s", got)
	}
}

func TestRewriteDisks(t *testing.T) {
	const in = `<domain><name>web</name><devices>
<disk type='file' device='disk' snapshot='external'>
  <driver name="qemu" type="raw" cache='none'/>
  <source file="/img/a&amp;b.img" index='1'/>
  <backingStore type='file'><format type='raw'/><source file='/img/base.img'/><backingStore/></backingStore>
  <target dev='vda' bus='virtio'/>
</disk>
<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/img/a&amp;b.img.2'/><backingStore/><target dev='vdb'/></disk>
<disk type='file' device='cdrom'><driver name='qemu' type='raw'/><source file='/iso/a.iso'/><target dev='sda'/></disk>
</devices></domain>`
	const want = `<domain><name>web</name><devices>
<disk type='file' device='disk' snapshot='external'>
  <driver name="qemu" type='qcow2' cache='none'/>
  <source file='/new/$1&amp;a.qcow2' index='1'/>
  
  <target dev='vda' bus='virtio'/>
</disk>
<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='/new/b.qcow2'/><target dev='vdb'/></disk>
<disk type='file' device='cdrom'><driver name='qemu' type='raw'/><source file='/iso/a.iso'/><target dev='sda'/></disk>
</devices></domain>`
	got, err := rewriteDisks(in, []migrationDisk{{"vda", "/new/$1&a.qcow2", "qcow2"}, {"vdb", "/new/b.qcow2", "qcow2"}})
	if err != nil || got != want {
		t.Errorf("%v\n%s", err, got)
	}
	if _, err := rewriteDisks(in, []migrationDisk{{"vdc", "/new/c.qcow2", "qcow2"}}); err == nil {
		t.Error("a disk that is not in the definition was accepted")
	}
}

// change replaces text in the definition of a VM.
func (f fakeHosts) change(host, name, old, new string) {
	f.t.Helper()
	file := host + "/vms/" + name + "/xml"
	xml := f.read(file)
	if !strings.Contains(xml, old) {
		f.t.Fatalf("no %q in the definition", old)
	}
	f.write(file, strings.Replace(xml, old, new, 1)+"\n")
}

func TestOfflineMigrationKeepsUEFIVariables(t *testing.T) {
	for name, state := range map[string]string{"running": "running", "off": "shut off"} {
		t.Run(name, func(t *testing.T) {
			eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
				f.addVM("src", "web", fakeUUID, state, "qcow2", "guest data")
				f.write("src/nvram/web & co_VARS.fd", "boot entries")
				f.change("src", "web", "<devices>", "<os firmware='efi'>\n<nvram template='/usr/share/OVMF_VARS.fd' format='raw'>"+f.dir+"/src/nvram/web &amp; co_VARS.fd</nvram>\n</os>\n<devices>")
				// The fake reads the path as it is written.
				if err := os.Symlink("web & co_VARS.fd", filepath.Join(f.dir, "src/nvram/web &amp; co_VARS.fd")); err != nil {
					t.Fatal(err)
				}
				f.write("dst/images/web-nvram.fd", "someone else's")
				if err := migrate(MTLSOptions{}); err != nil {
					t.Fatal(err)
				}
				if got := f.read("dst/images/web-nvram-2.fd"); got != "boot entries" {
					t.Errorf("UEFI variables on the destination: %q", got)
				}
				if got := f.read("dst/images/web-nvram.fd"); got != "someone else's" {
					t.Errorf("the existing file is now %q", got)
				}
				if xml := f.read("dst/vms/web/xml"); !strings.Contains(xml, "<nvram template='/usr/share/OVMF_VARS.fd' format='raw'>"+f.dir+"/dst/images/web-nvram-2.fd</nvram>") {
					t.Errorf("definition on the destination:\n%s", xml)
				}
			})
		})
	}
}

func TestOfflineMigrationRollbackRemovesUEFIVariables(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
		f.write("src/nvram/web.fd", "boot entries")
		f.change("src", "web", "<devices>", "<os><nvram>"+f.dir+"/src/nvram/web.fd</nvram></os>\n<devices>")
		f.write("bin/unstartable", "")
		if err := migrate(MTLSOptions{}); err == nil {
			t.Fatal("a VM that cannot start on the destination was accepted")
		}
		if got := f.read("src/nvram/web.fd"); got != "boot entries" {
			t.Errorf("UEFI variables on the source: %q", got)
		}
		if left, _ := os.ReadDir(filepath.Join(f.dir, "dst/images")); len(left) != 0 {
			t.Errorf("left on the destination: %v", left)
		}
	})
}

// A VM that has never run has no file yet.
func TestOfflineMigrationWithoutUEFIVariablesYet(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
		f.change("src", "web", "<devices>", "<os><nvram>"+f.dir+"/new.fd</nvram></os>\n<devices>")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestOfflineMigrationKeepsAutostart(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
		f.write("src/vms/web/autostart", "")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(f.dir, "dst/vms/web/autostart")); err != nil {
			t.Error("the VM no longer starts with its host")
		}
	})
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(f.dir, "dst/vms/web/autostart")); err == nil {
			t.Error("autostart was turned on")
		}
	})
}

func TestOfflineMigrationKeepsTheConsolePassword(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.change("src", "web", "  </devices>", "    <graphics type='vnc' listen='0.0.0.0' passwd='secret1'/>\n  </devices>")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := f.read("dst/vms/web/xml"); !strings.Contains(got, "passwd='secret1'") {
			t.Errorf("no console password on the destination:\n%s", got)
		}
		if got := f.read("log"); strings.Contains(got, "secret1") {
			t.Error("the password was on a command line")
		}
	})
}

func TestOfflineMigrationRefusesToLoseState(t *testing.T) {
	const cdrom = "<disk type='file' device='cdrom'>"
	for name, c := range map[string]struct {
		prepare func(f fakeHosts)
		want    string
	}{
		"snapshots": {func(f fakeHosts) { f.write("src/vms/web/snapshots", "before upgrade\nafter upgrade\n") }, "2 snapshot(s)"},
		"TPM": {func(f fakeHosts) {
			f.change("src", "web", cdrom, "<tpm model='tpm-crb'><backend type='emulator' version='2.0'/></tpm>\n"+cdrom)
		}, "virtual TPM"},
		"saved memory": {func(f fakeHosts) { f.write("src/vms/web/saved", "") }, "is saved"},
		"UEFI variables on the network": {func(f fakeHosts) {
			f.change("src", "web", "<devices>", "<os><nvram type='network'><source protocol='iscsi' name='x'/></nvram></os>\n<devices>")
		}, "UEFI variables"},
	} {
		t.Run(name, func(t *testing.T) {
			eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
				f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
				c.prepare(f)
				if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("got %v", err)
				}
				f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
				if strings.Contains(f.read("log"), "src shutdown") {
					t.Error("the VM was stopped first")
				}
			})
		})
	}
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.write("src/vms/web/snapshots", "before upgrade\n")
		if err := migrate(MTLSOptions{DiscardSnapshots: true}); err != nil {
			t.Errorf("after the loss was confirmed: %v", err)
		}
	})
}

func TestRewriteNVRAMWithASourceElement(t *testing.T) {
	const definition = "<domain><os><nvram type='file' format='qcow2'>\n<source file='/old/VARS.qcow2'/>\n</nvram></os></domain>"
	if file, err := nvramFile(definition); err != nil || file != "/old/VARS.qcow2" {
		t.Fatalf("%q, %v", file, err)
	}
	out, err := rewriteNVRAM(definition, "/new/VARS.fd")
	if err != nil {
		t.Fatal(err)
	}
	if file, err := nvramFile(out); err != nil || file != "/new/VARS.fd" {
		t.Errorf("%q, %v in %s", file, err, out)
	}
}

// The VM ran on the destination before and was saved there, for example when
// that host was shut down. Its next start there would load the old memory.
func TestMigrationRefusesADestinationWithOldMemory(t *testing.T) {
	prepare := func(f fakeHosts) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.addVM("dst", "web", fakeUUID, "shut off", "qcow2", "leftover")
		f.write("dst/vms/web/saved", "")
	}
	const want = "virsh managedsave-remove " + fakeUUID
	t.Run("offline", func(t *testing.T) {
		eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
			prepare(f)
			if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("got %v", err)
			}
			f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
			f.untouched("dst", "web", fakeUUID, "shut off", "qcow2", "leftover")
		})
	})
	for _, transport := range []string{"tls", "ssh"} {
		t.Run("live/"+transport, func(t *testing.T) {
			f := newFakeHosts(t)
			prepare(f)
			live := func() (string, bool) {
				migrated := false
				w := httptest.NewRecorder()
				handleMigrateWithChecks(w, models.CommandRequest{Action: "MIGRATE", Params: map[string]string{"destination": "192.0.2.20", "migration_transport": transport}}, "web",
					func(context.Context, string) (string, error) { return "running", nil },
					func(string, string) error { return nil },
					func([]string, string, string, string) ([]byte, error) { migrated = true; return nil, nil })
				return w.Body.String(), migrated
			}
			if msg, migrated := live(); migrated || !strings.Contains(msg, want) {
				t.Errorf("migrated=%v: %s", migrated, msg)
			}
			f.write("hook", `[ "$host $cmd" = "dst dominfo" ] && { echo "error: synthetic" >&2; exit 1; }`)
			if msg, migrated := live(); migrated || !strings.Contains(msg, "cannot check whether") {
				t.Errorf("not known: migrated=%v: %s", migrated, msg)
			}
			f.write("hook", "")
			if err := os.Remove(filepath.Join(f.dir, "dst/vms/web/saved")); err != nil {
				t.Fatal(err)
			}
			if msg, migrated := live(); !migrated {
				t.Errorf("without saved memory: %s", msg)
			}
		})
	}
}

func TestLiveMigrationKeepsAutostart(t *testing.T) {
	for name, on := range map[string]bool{"on": true, "off": false} {
		t.Run(name, func(t *testing.T) {
			f := newFakeHosts(t)
			f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
			if on {
				f.write("src/vms/web/autostart", "")
			}
			w := httptest.NewRecorder()
			handleMigrateWithChecks(w, models.CommandRequest{Action: "MIGRATE", Params: map[string]string{"destination": "192.0.2.20", "migration_transport": "tls", "copy_storage": "true"}}, "web",
				func(context.Context, string) (string, error) { return "running", nil },
				func(string, string) error { return nil },
				func([]string, string, string, string) ([]byte, error) {
					return nil, os.Rename(filepath.Join(f.dir, "src/vms/web"), filepath.Join(f.dir, "dst/vms/web")) // libvirt drops the flag
				})
			if !on && strings.Contains(f.read("log"), "dst autostart") {
				t.Error("autostart was turned on")
			}
			if on && !strings.Contains(f.read("log"), "dst autostart web") {
				t.Errorf("autostart was not carried over:\n%s", f.read("log"))
			}
			if w.Code != 200 || !strings.Contains(w.Body.String(), "old disk files are still on the source") {
				t.Errorf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// Somebody starts the VM or changes its disk while it is copied: with virsh,
// or through a server that does not know better. The copy is worthless then,
// and the original must not be removed.
func TestOfflineMigrationWhenTheSourceChangesMeanwhile(t *testing.T) {
	for label, c := range map[string]struct{ step, change, state, data string }{
		"started during the copy":     {"vol-upload|scp", `echo running >"$FAKE/src/vms/web/state"`, "running", "guest data"},
		"written during the copy":     {"vol-upload|scp", `echo QFInewer >"$FAKE/src/images/web.qcow2"`, "shut off", "newer"},
		"started before the clean-up": {"start", `echo running >"$FAKE/src/vms/web/state"`, "running", "guest data"},
		"written before the clean-up": {"start", `echo QFInewer >"$FAKE/src/images/web.qcow2"`, "shut off", "newer"},
	} {
		t.Run(label, func(t *testing.T) {
			eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
				f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
				f.write("hook", `if [ "$host" = dst ]; then case $cmd in `+c.step+`) [ -e "$FAKE/changed" ] || { : >"$FAKE/changed"; `+c.change+`; } ;; esac; fi
`)
				if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), "stays here") {
					t.Errorf("got %v", err)
				}
				f.untouched("src", "web", fakeUUID, c.state, "qcow2", c.data)
				if left, _ := os.ReadDir(filepath.Join(f.dir, "dst/images")); len(left) != 0 || f.read("dst/vms/web/uuid") != "" {
					t.Errorf("left on the destination: %v, VM %q", left, f.read("dst/vms/web/uuid"))
				}
			})
		})
	}
}

func TestNoCommandDuringAMigration(t *testing.T) {
	f := newFakeHosts(t)
	f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
	f.addVM("src", "db", otherUUID, "shut off", "qcow2", "other VM")
	setLiveMigrateActive("m", "web", "198.51.100.2", true)
	defer setLiveMigrateActive("m", "web", "", false)
	run := func(name, uuid string) string {
		w := httptest.NewRecorder()
		runCommandBody(w, models.CommandRequest{Action: "START", VMName: name, VMUUID: uuid})
		return w.Body.String()
	}
	if got := run("web", fakeUUID) + run("web", ""); strings.Count(got, "being migrated") != 2 || f.read("src/vms/web/state") != "shut off" {
		t.Errorf("the VM is %s: %s", f.read("src/vms/web/state"), got)
	}
	if got := run("db", otherUUID); strings.Contains(got, "being migrated") {
		t.Errorf("another VM: %s", got)
	}
}

func TestCancelMigration(t *testing.T) {
	for label, c := range map[string]struct {
		status       MigrationStatus
		offline, job bool
		vm           string
		code         int
		answer       string
		cancelled    bool // the offline migration
	}{
		"live":                          {status: MigrationStatus{Active: true, VMName: "web", Phase: "live-migrate"}, job: true, vm: "web", code: 200, answer: `"offline":false`},
		"live without a job":            {status: MigrationStatus{Active: true, VMName: "web", Phase: "live-migrate"}, vm: "web", code: 409, answer: "no job is active"},
		"live after an agent's restart": {job: true, vm: "web", code: 200, answer: `"offline":false`},
		"offline":                       {status: MigrationStatus{Active: true, VMName: "web", Phase: "transfer"}, offline: true, vm: "web", code: 200, answer: `"offline":true`, cancelled: true},
		"offline, whatever runs":        {status: MigrationStatus{Active: true, VMName: "web", Phase: "transfer"}, offline: true, code: 200, answer: `"vm":"web"`, cancelled: true},
		"offline, too late":             {status: MigrationStatus{Active: true, VMName: "web", Phase: "cleanup"}, offline: true, vm: "web", code: 409, answer: "too late"},
		"another VM":                    {status: MigrationStatus{Active: true, VMName: "db", Phase: "transfer"}, offline: true, vm: "web", code: 409, answer: "no job is active"},
		"nothing":                       {code: 404, answer: "no migration"},
	} {
		t.Run(label, func(t *testing.T) {
			f := newFakeHosts(t)
			f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
			if c.job {
				f.write("job", "")
			}
			cancelled := false
			migStatusMu.Lock()
			migStatus = c.status
			if c.offline {
				migCancel = func() { cancelled = true }
			}
			migStatusMu.Unlock()
			t.Cleanup(func() {
				migStatusMu.Lock()
				migStatus, migCancel = MigrationStatus{}, nil
				migStatusMu.Unlock()
			})
			w := httptest.NewRecorder()
			handleCancelMigrate(w, httptest.NewRequest("POST", "/cancel-migrate?vm="+c.vm, nil))
			if w.Code != c.code || !strings.Contains(w.Body.String(), c.answer) || cancelled != c.cancelled {
				t.Errorf("%d %s, offline migration cancelled: %v", w.Code, w.Body, cancelled)
			}
			if _, err := os.Stat(filepath.Join(f.dir, "job")); c.job && err == nil {
				t.Error("libvirt's job goes on")
			}
		})
	}
}

func TestCancelledUploadEndsItsInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &cancelReader{ctx, strings.NewReader("disk data")}
	buf := make([]byte, 4)
	if n, err := r.Read(buf); n != 4 || err != nil {
		t.Fatalf("before: %d, %v", n, err)
	}
	cancel()
	if n, err := r.Read(buf); n != 0 || err != io.EOF {
		t.Errorf("after the cancellation: %d, %v, want the end", n, err)
	}
}

// The destination starts the VM and is not reachable from then on.
const lostAtStart = `if [ "$host" = dst ]; then
  [ "$cmd" = start ] && { echo running >"$vms/web/state"; : >"$FAKE/lost"; }
  [ -e "$FAKE/lost" ] && { echo x >>"$FAKE/refused"; [ "$(wc -l <"$FAKE/refused")" -lt "$(cat "$FAKE/refuse")" ] || rm "$FAKE/lost"; echo "error: unable to connect to server" >&2; exit 1; }
fi
:`

func TestOfflineMigrationNeverRunsTheVMTwice(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.write("hook", lostAtStart)
		f.write("refuse", "1000000")
		err := migrate(MTLSOptions{})
		if err == nil || !strings.Contains(err.Error(), "web may run on the destination now") {
			t.Errorf("got %v", err)
		}
		f.untouched("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
		if f.read("dst/vms/web/state") != "running" || f.read("dst/images/web-vda.qcow2") != "QFIguest data" {
			t.Error("the disk of a VM that may run was removed")
		}
	})
}

func TestOfflineMigrationRollsBackWhenTheDestinationAnswersAgain(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.write("hook", lostAtStart)
		f.write("refuse", "5") // start, then destroy, undefine and list, then destroy
		rollbackWait = 20 * time.Second
		if err := migrate(MTLSOptions{}); err == nil || strings.Contains(err.Error(), "may run") {
			t.Errorf("got %v", err)
		}
		f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
		if f.read("dst/vms/web/uuid") != "" || f.read("dst/images/web-vda.qcow2") != "" {
			t.Error("the VM was not removed from the destination")
		}
	})
}

// endOfMigration runs an offline migration as the server starts it. While
// holdUntilGo waits, during runs once.
func endOfMigration(t *testing.T, f fakeHosts, transport string, during func()) MigrationStatus {
	t.Helper()
	startOfflineMigrate("web", "198.51.100.2", "m1", false, transport, f.withAgent(MTLSOptions{}))
	end := time.Now().Add(20 * time.Second)
	for f.read("held") == "" && getMigStatus().Active && time.Now().Before(end) {
		time.Sleep(time.Millisecond)
	}
	during()
	f.write("go", "x")
	for getMigStatus().Active && time.Now().Before(end) {
		time.Sleep(time.Millisecond)
	}
	return getMigStatus()
}

func cancelRequest() int {
	w := httptest.NewRecorder()
	handleCancelMigrate(w, httptest.NewRequest(http.MethodPost, "/migrate-cancel?vm=web", nil))
	return w.Code
}

const holdUntilGo = `echo x >"$FAKE/held"; while [ ! -e "$FAKE/go" ]; do sleep 0.01; done`

func TestCancelledMigrationSaysThatTheVMStaysOff(t *testing.T) {
	for _, transport := range []string{"tls", "ssh"} {
		t.Run(transport, func(t *testing.T) {
			f := newFakeHosts(t)
			f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
			f.write("refuse", "1000000")
			f.write("hook", `[ "$host $cmd" = "dst start" ] && { echo running >"$vms/web/state"; : >"$FAKE/lost"; `+holdUntilGo+`; }
`+lostAtStart)
			got := endOfMigration(t, f, transport, func() {
				if code := cancelRequest(); code != http.StatusOK {
					t.Errorf("cancel: %d", code)
				}
			})
			for _, text := range []string{got.Error, got.Detail} {
				if !strings.Contains(text, "web may run on the destination now") || strings.Contains(text, "restored") {
					t.Errorf("reported: %q", text)
				}
			}
			if state := f.read("src/vms/web/state"); state != "shut off" {
				t.Errorf("the source is %s", state)
			}
		})
	}
}

func TestFailedMigrationSaysThatTheVMDidNotStartAgain(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.write("hook", `[ "$cmd" = start ] && { echo "error: no memory on $host" >&2; exit 1; }
:`)
		if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), "no memory on dst") || !strings.Contains(err.Error(), "no memory on src") {
			t.Errorf("got %v", err)
		}
	})
}

// The server takes "failed" for the end, and notifies only once.
func TestMigrationHasNotFailedBeforeItIsRolledBack(t *testing.T) {
	for _, transport := range []string{"tls", "ssh"} {
		t.Run(transport, func(t *testing.T) {
			f := newFakeHosts(t)
			f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
			f.write("hook", `case "$host $cmd" in
"dst start") echo "error: no memory" >&2; exit 1 ;;
"dst destroy") `+holdUntilGo+` ;;
esac
:`)
			got := endOfMigration(t, f, transport, func() {
				if s := getMigStatus(); !s.Active || s.Phase != "rollback" {
					t.Errorf("during the rollback: %+v", s)
				}
				if code := cancelRequest(); code != http.StatusConflict {
					t.Errorf("cancel during the rollback: %d", code)
				}
			})
			if got.Phase != "failed" || !strings.Contains(got.Error, "no memory") {
				t.Errorf("at the end: %+v", got)
			}
			f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
		})
	}
}

// Backup programs leave checkpoints, with which libvirt keeps the definition.
func TestAVMWithCheckpointsLeavesTheHost(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "guest data")
		f.write("src/vms/web/checkpoints", "daily")
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		if f.read("src/vms/web/uuid") != "" {
			t.Error("the VM is still on the source")
		}
		f.addVM("src", "test-vm", fakeUUID, "running", "qcow2", "guest data")
		f.write("src/vms/test-vm/checkpoints", "daily")
		if result := deleteVMTestResponse(t, nil); !result.Success || f.read("src/vms/test-vm/uuid") != "" {
			t.Errorf("deleting it: %+v", result)
		}
		if f.read("src/images/test-vm.qcow2") == "" {
			t.Error("its disk is gone")
		}
	})
}
