package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A pool's directory becomes a place the API may write to and delete from as
// root, so it must not be possible to declare a system directory a pool.
func TestPoolPathRefusal(t *testing.T) {
	for _, path := range []string{
		"/", "/etc", "/etc/cron.d", "/usr/local/bin", "/root", "/root/.ssh", "/boot", "/dev/shm", "/proc/1",
		"/run/systemd", "/tmp/x", "/var", "/var/lib", "/var/lib/libvirt", "/var/lib/libvirt/qemu",
		"/var/lib/libvirt/qemu/nvram", "/var/lib/libvirt/swtpm", "/var/lib/libvirt/network", "/var/lib/libvirt/.x",
		"/var/lib/kvm-migrator/.ssh", "/var/lib/dpkg/info", "/var/spool/cron", "/home", "/home/alice",
		"/home/alice/.ssh", "/opt", "/opt/kvm-center", "/opt/kvm-center/bin", "/srv/vms/../../etc", "/srv/.hidden",
	} {
		if poolPathRefusal(path) == "" {
			t.Errorf("%s accepted as a pool path", path)
		}
	}
	for _, path := range []string{
		"/var/lib/libvirt/images", "/var/lib/libvirt/images/fast", "/var/lib/libvirt/boot", "/var/lib/libvirt/mirror-pool", "/data", "/srv/vms",
		"/mnt/tank/vms", "/home/alice/vms", "/opt/vms", "/etcetera",
	} {
		if reason := poolPathRefusal(path); reason != "" {
			t.Errorf("%s refused: %s", path, reason)
		}
	}
}

func TestPoolPathRefusalFollowsLinks(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("/etc", link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, link + "/not-created-yet/deeper"} {
		if reason := poolPathRefusal(path); !strings.Contains(reason, "/etc") {
			t.Errorf("%s: refusal %q does not name the real directory", path, reason)
		}
	}
}

func TestPoolDefineRefusesSystemDirectory(t *testing.T) {
	bin := t.TempDir()
	called := filepath.Join(bin, "called")
	if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte("#!/bin/sh\necho x >> "+called+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for _, body := range []string{
		`{"name":"p","path":"/etc"}`,
		`{"name":"--print-xml","path":"/srv/kvmc-test-must-not-exist"}`,
	} {
		w := httptest.NewRecorder()
		handlePoolDefine(w, httptest.NewRequest(http.MethodPost, "/pool-define", strings.NewReader(body)))
		if !strings.Contains(w.Body.String(), `"success":false`) {
			t.Errorf("%s: %s", body, w.Body)
		}
	}
	if _, err := os.Stat(called); !os.IsNotExist(err) {
		t.Fatal("virsh was run for a refused pool")
	}
}

// The virsh here answers like libvirt 11.10.
func TestPoolDefineCanBeRepeated(t *testing.T) {
	bin := t.TempDir()
	root, err := os.MkdirTemp("/var/tmp", "kvmc-test-") // hidden directories are refused
	if err != nil {
		t.Fatal(err)
	}
	old := libvirtDataRoot
	libvirtDataRoot = root
	t.Cleanup(func() { libvirtDataRoot = old; _ = os.RemoveAll(root) })
	dir := filepath.Join(root, "pool")
	if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte(`#!/bin/sh
echo "$1" >> `+bin+`/calls
fail() { echo "error: $1" >&2; exit 1; }
case $1 in
pool-dumpxml) [ -f `+bin+`/defined ] || fail "Storage pool not found: no storage pool with matching name '$2'"
  echo "<pool type='dir'><target><path>$(cat `+bin+`/defined)</path></target></pool>" ;;
pool-define-as) [ ! -f `+bin+`/defined ] || fail "operation failed: pool '$2' already exists with uuid 1"
  echo "$5" > `+bin+`/defined ;;
pool-start) [ -f `+bin+`/fail-start ] && fail "cannot open directory"
  [ ! -f `+bin+`/active ] || fail "Requested operation is not valid: storage pool '$2' is already active"
  touch `+bin+`/active ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	define := func(path string) string {
		w := httptest.NewRecorder()
		handlePoolDefine(w, httptest.NewRequest(http.MethodPost, "/pool-define", strings.NewReader(`{"name":"p","path":"`+path+`","autostart":true}`)))
		return w.Body.String()
	}
	if err := os.WriteFile(filepath.Join(bin, "fail-start"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := define(dir); !strings.Contains(got, `"success":false`) || !strings.Contains(got, "cannot open directory") {
		t.Errorf("start fails: %s", got)
	}
	_ = os.Remove(filepath.Join(bin, "fail-start"))
	for _, attempt := range []string{"finishing the first attempt", "sending it again"} {
		if got := define(dir + "/"); !strings.Contains(got, `"success":true`) {
			t.Errorf("%s: %s", attempt, got)
		}
	}
	other := dir + "-other"
	if got := define(other); !strings.Contains(got, `"success":false`) || !strings.Contains(got, "exists already, at "+dir) {
		t.Errorf("another directory: %s", got)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Error("a directory was made for a refused pool")
	}
	calls, _ := os.ReadFile(filepath.Join(bin, "calls"))
	if n := strings.Count(string(calls), "pool-build"); n != 1 {
		t.Errorf("pool-build ran %d times", n)
	}
}
