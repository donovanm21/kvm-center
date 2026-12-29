package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Stand-ins for the commands that an offline migration runs. They act on two
// hosts that are plain directories, and are strict where the real tools are:
// a VM starts only if every disk exists in the format its definition states.
const (
	fakeVirsh = `#!/bin/sh
host=${FAKE_HOST:-src}
if [ "$1" = -c ]; then case $2 in qemu+tls:*) host=dst ;; esac; shift 2; fi
echo "$host $*" >>"$FAKE/log"
vms=$FAKE/$host/vms; cmd=$1; shift
last() { for a; do :; done; echo "$a"; }
known() { [ -d "$vms/$1" ] || { echo "error: failed to get domain '$1'" >&2; exit 1; }; }
case $cmd in
domstate) known "$1"; cat "$vms/$1/state" ;;
dumpxml) n=$(last "$@"); known "$n"; cat "$vms/$n/xml" ;;
shutdown|destroy) known "$1"; echo "shut off" >"$vms/$1/state" ;;
start)
  state=running; [ "$1" = --paused ] && { state=paused; shift; }
  known "$1"
  tr '\n' ' ' <"$vms/$1/xml" | sed 's/<disk /\n&/g' | grep "^<disk .*device='disk'" >"$FAKE/disks"
  while read -r disk; do
    file=$(echo "$disk" | sed -n "s/.*<source file='\([^']*\)'.*/\1/p" | sed 's/&amp;/\&/g')
    type=$(echo "$disk" | sed -n "s/.*<driver [^>]*type='\([^']*\)'.*/\1/p")
    [ -f "$file" ] || { echo "error: Cannot access storage file '$file'" >&2; exit 1; }
    [ "$(head -c 3 "$file")" = QFI ] && real=qcow2 || real=raw
    [ "$real" = "$type" ] || { echo "error: $file is $real, not $type" >&2; exit 1; }
  done <"$FAKE/disks"
  echo "$1 $state" >>"$FAKE/$host/started"; echo "$state" >"$vms/$1/state" ;;
define)
  cat "$1" >"$FAKE/define.xml"
  n=$(sed -n 's/.*<name>\(.*\)<\/name>.*/\1/p' "$FAKE/define.xml"); u=$(sed -n 's/.*<uuid>\(.*\)<\/uuid>.*/\1/p' "$FAKE/define.xml")
  if [ -d "$vms/$n" ] && [ "$(cat "$vms/$n/uuid")" != "$u" ]; then echo "error: domain '$n' already exists" >&2; exit 1; fi
  mkdir -p "$vms/$n"; cp "$FAKE/define.xml" "$vms/$n/xml"; echo "$u" >"$vms/$n/uuid"; echo "shut off" >"$vms/$n/state" ;;
undefine) known "$1"; rm -r "$vms/$1" ;;
list) case "$*" in *--uuid*) cat "$vms"/*/uuid 2>/dev/null; : ;; *) ls "$vms" ;; esac ;;
domuuid) known "$1"; cat "$vms/$1/uuid" ;;
domname) for v in "$vms"/*; do [ "$(cat "$v/uuid" 2>/dev/null)" = "$1" ] && basename "$v" && exit 0; done; echo "error: failed to get domain" >&2; exit 1 ;;
capabilities) echo "<capabilities><host><uuid>$(cat "$FAKE/$host/id")</uuid></host></capabilities>" ;;
pool-list) echo default ;;
pool-info|pool-refresh) ;;
pool-dumpxml) echo "<pool><target><path>$FAKE/$host/images</path></target></pool>" ;;
vol-create-as) [ -e "$FAKE/$host/images/$2" ] && { echo "error: storage volume '$2' exists already" >&2; exit 1; }; : >"$FAKE/$host/images/$2" ;;
vol-info) [ -e "$FAKE/$host/images/$3" ] || { echo "error: failed to get vol '$3'" >&2; exit 1; } ;;
vol-delete) rm "$FAKE/$host/images/$3" ;;
vol-upload) stat -c '%a' "$(dirname "$4")" "$4" >>"$FAKE/copy-modes"; echo "$4" >>"$FAKE/copies"; cat "$4" >"$FAKE/$host/images/$3" ;;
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
  if [ -n "$raw" ]; then echo "$data" >"$dst"; else echo "QFI$data" >"$dst"; fi ;;
esac
`
	fakeSSH = `#!/bin/sh
for a; do cmd=$a; done
FAKE_HOST=dst exec sh -c "$cmd"
`
	fakeSCP = `#!/bin/sh
for a; do from=$to; to=$a; done
stat -c '%a' "$(dirname "$from")" "$from" >>"$FAKE/copy-modes"; echo "$from" >>"$FAKE/copies"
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
	for name, script := range map[string]string{"virsh": fakeVirsh, "qemu-img": fakeQemuImg, "ssh": fakeSSH, "scp": fakeSCP} {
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
	poll, images, work := migrationPoll, imageDir, migrationWorkDir
	migrationPoll, imageDir, migrationWorkDir = time.Millisecond, filepath.Join(f.dir, "dst/images"), t.TempDir()
	t.Cleanup(func() { migrationPoll, imageDir, migrationWorkDir = poll, images, work })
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
		test(t, newFakeHosts(t), func(o MTLSOptions) error {
			return offlineMigrateMTLS(context.Background(), "web", "198.51.100.2", o)
		})
	})
	t.Run("ssh", func(t *testing.T) {
		test(t, newFakeHosts(t), func(MTLSOptions) error {
			return offlineMigrate(context.Background(), "web", "198.51.100.2", false)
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
