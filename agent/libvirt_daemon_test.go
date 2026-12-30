package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A systemctl with two files of unit names, "active" and "enabled". Like the
// real one, it refuses to add a socket to a service that runs, and is-active
// succeeds when one of the units is active.
const unitsSystemctl = `#!/bin/bash
dir=$(dirname "$0"); action=$1; shift
echo "$action $*" >>"$dir/calls"
has() { grep -qx "$2" "$dir/$1"; }
case "$action" in
is-active | is-enabled) for u in "$@"; do has "${action#is-}" "$u" && exit 0; done; exit 3 ;;
stop) for u in "$@"; do sed -i "/^$u\$/d" "$dir/active"; done ;;
start)
  for u in "$@"; do
    [ "$u" = virtproxyd-tls.socket ] && has active virtproxyd.service && { echo "Socket service virtproxyd.service already active, refusing." >&2; exit 1; }
    echo "$u" >>"$dir/active"
  done ;;
disable)
  [ "$1" = --now ] && shift
  for u in "$@"; do
    [ "$u" = "$(cat "$dir/missing" 2>/dev/null)" ] && { echo "Unit file $u does not exist." >&2; exit 1; }
    sed -i "/^$u\$/d" "$dir/active" "$dir/enabled"
  done ;;
esac
`

func fakeUnits(t *testing.T, active, enabled string) (lines func(string) string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{"systemctl": unitsSystemctl, "active": active, "enabled": enabled, "calls": "", "servercert.pem": ""} {
		if content != "" && name != "systemctl" {
			content = strings.ReplaceAll(content, " ", "\n") + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	oldCert := libvirtServerCertPath
	libvirtServerCertPath, migrationPort.retired = filepath.Join(dir, "servercert.pem"), false
	t.Cleanup(func() { libvirtServerCertPath, migrationPort.retired = oldCert, false })
	return func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(data)), " ")
	}
}

func TestMigrationPortIsOpenedForTheRunningLibvirt(t *testing.T) {
	for _, c := range []struct {
		label, active, enabled string
		opened                 bool
		wantErr, wantActive    string
	}{
		{"after a reboot of Rocky Linux 9", "virtqemud.socket virtproxyd.service", "libvirtd-tls.socket", true, "",
			"virtqemud.socket virtproxyd.socket virtproxyd-tls.socket"},
		{"libvirtd with its socket", "libvirtd.service libvirtd-tls.socket", "libvirtd-tls.socket", false, "", "libvirtd.service libvirtd-tls.socket"},
		{"virtqemud with its socket", "virtqemud.service virtproxyd-tls.socket", "virtproxyd-tls.socket", false, "", "virtqemud.service virtproxyd-tls.socket"},
		{"closed by the operator", "virtqemud.socket", "", false, "", "virtqemud.socket"},
		{"libvirtd started before its socket", "libvirtd.service", "libvirtd-tls.socket", false, "libvirtd-tls.socket is enabled but not active", "libvirtd.service"},
	} {
		units := fakeUnits(t, c.active, c.enabled)
		opened, err := openMigrationPort()
		if opened != c.opened || (err == nil) != (c.wantErr == "") || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: opened %v, error %v", c.label, opened, err)
		}
		if got := units("active"); got != c.wantActive {
			t.Errorf("%s: active: %s, want %s", c.label, got, c.wantActive)
		}
	}
	units := fakeUnits(t, "virtqemud.socket", "libvirtd-tls.socket")
	libvirtServerCertPath += ".missing"
	if opened, err := openMigrationPort(); opened || err != nil || units("calls") != "" {
		t.Errorf("a host that is not enrolled: opened %v, error %v, calls %s", opened, err, units("calls"))
	}
}

func TestRetiredHostKeepsTheMigrationPortClosed(t *testing.T) {
	units := fakeUnits(t, "virtqemud.socket virtproxyd-tls.socket", "libvirtd-tls.socket virtproxyd-tls.socket")
	if err := closeMigrationPort(); err != nil {
		t.Fatal(err)
	}
	if units("active") != "virtqemud.socket" || units("enabled") != "" {
		t.Errorf("active: %s; enabled: %s", units("active"), units("enabled"))
	}
	if opened, err := openMigrationPort(); opened || err != nil {
		t.Errorf("opened again: %v, %v", opened, err)
	}

	// A host that has only one of the two kinds of libvirt.
	units = fakeUnits(t, "libvirtd.service libvirtd-tls.socket", "libvirtd-tls.socket")
	if err := os.WriteFile(filepath.Join(filepath.Dir(libvirtServerCertPath), "missing"), []byte("virtproxyd-tls.socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := closeMigrationPort(); err != nil || units("active") != "libvirtd.service" {
		t.Errorf("error %v, active: %s", err, units("active"))
	}
}

func TestRevocationListIsLoadedIntoTheRunningLibvirt(t *testing.T) {
	for active, want := range map[string]string{
		"libvirtd.service": "-c libvirtd:///system server-update-tls libvirtd",
		"virtqemud.socket": "-c libvirtd:///system server-update-tls virtproxyd",
	} {
		fakeUnits(t, active, "")
		log := filepath.Join(filepath.Dir(libvirtServerCertPath), "virt-admin.log")
		if err := os.WriteFile(filepath.Join(filepath.Dir(log), "virt-admin"), []byte("#!/bin/sh\n[ \"$2\" = libvirtd:///system ] || { echo \"error: Failed to connect socket\" >&2; exit 1; }\necho \"$*\" >"+log+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := loadLibvirtTLS(); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(log); strings.TrimSpace(string(got)) != want {
			t.Errorf("%s: %s", active, got)
		}
	}
}
