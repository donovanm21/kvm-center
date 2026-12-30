package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// poolHost puts stand-ins for the native tools on PATH. The host has one
// storage pool. It returns the pool, a directory outside it, and a function
// that reads the calls that would have changed something.
func poolHost(t *testing.T) (pool, outside string, calls func() string) {
	t.Helper()
	dir := t.TempDir()
	pool, outside = filepath.Join(dir, "pool"), filepath.Join(dir, "outside")
	bin, log := filepath.Join(dir, "bin"), filepath.Join(dir, "calls")
	for _, d := range []string{pool, outside, bin} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{
		"virsh": `case $1 in
pool-list) case "$*" in *--name*) echo data ;; *) printf ' Name   State    Autostart\n-----\n data   active   yes\n' ;; esac ;;
pool-info) echo 'State: running' ;;
pool-dumpxml) echo "<pool type='dir'><target><path>` + pool + `</path></target></pool>" ;;
vol-pool) exit 1 ;;
domstate) cat "` + dir + `/state" ;;
change-media) case "$(cat "` + dir + `/state") $*" in "shut off"*--live*) echo "error: Requested operation is not valid: domain is not running" >&2; exit 1 ;; esac; echo "virsh $*" >>"` + log + `" ;;
dumpxml) case "$*" in *--security-info*) cat "` + dir + `/vm.xml" ;; *) sed "s/ passwd='[^']*'//" "` + dir + `/vm.xml" ;; esac ;;
define) cp "$2" "` + dir + `/vm.xml"; echo "virsh $*" >>"` + log + `" ;;
"$(cat "` + dir + `/refused" 2>/dev/null)") echo "error: refused" >&2; exit 1 ;;
*) echo "virsh $*" >>"` + log + `" ;;
esac`,
		// As from version 4 on.
		"virt-install": `case "$*" in *--os-variant*) ;; *) [ "$VIRTINSTALL_OSINFO_DISABLE_REQUIRE" = 1 ] ||
  { echo "ERROR --osinfo/--os-variant OS name is required, but no value was set or detected."; exit 1; } ;; esac
echo "virt-install $*" >>"` + log + `"`,
		// Every image states its own qemu-img output.
		"qemu-img": `for a; do image=$a; done; cat "$image"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for file, data := range map[string]string{
		"state":             "shut off\n",
		"vm.xml":            "<domain><os><boot dev='hd'/></os><cpu mode='custom'/><devices><video><model type='vga'/></video></devices></domain>",
		"pool/a.iso":        "iso",
		"pool/plain.qcow2":  `{"filename":"` + pool + `/plain.qcow2","format":"qcow2"}`,
		"pool/chain.qcow2":  `{"filename":"` + pool + `/chain.qcow2","backing-filename":"plain.qcow2","full-backing-filename":"` + pool + `/plain.qcow2"}`,
		"outside/secret":    "{}",
		"pool/leak.qcow2":   `{"filename":"` + pool + `/leak.qcow2","backing-filename":"../outside/secret","full-backing-filename":"` + outside + `/secret"}`,
		"pool/deep.qcow2":   `{"filename":"` + pool + `/deep.qcow2","backing-filename":"leak.qcow2"}`,
		"pool/data.qcow2":   `{"format-specific":{"data":{"data-file":"` + outside + `/secret"}}}`,
		"pool/extent.vmdk":  `{"format-specific":{"data":{"extents":[{"filename":"` + outside + `/secret"}]}}}`,
		"pool/remote.qcow2": `{"backing-filename":"nbd://192.0.2.1/x"}`,
		"pool/json.qcow2":   `{"backing-filename":"json:{\"driver\":\"host_device\",\"filename\":\"/dev/sda\"}"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(pool, "link.iso")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return pool, outside, func() string {
		raw, _ := os.ReadFile(log)
		return string(raw)
	}
}

func TestVMCreateAcceptsOnlyPoolFiles(t *testing.T) {
	pool, outside, calls := poolHost(t)
	post := func(fields string) int {
		w := httptest.NewRecorder()
		handleVMCreate(w, httptest.NewRequest(http.MethodPost, "/vm-create",
			strings.NewReader(`{"name":"web","memory_mb":256,"vcpus":1,"disk_size_gb":1,`+fields+`}`)))
		return w.Code
	}
	for label, fields := range map[string]string{
		"device as disk":          `"import_disk":"/dev/null"`,
		"file outside as disk":    `"import_disk":"` + outside + `/secret"`,
		"climbing out":            `"import_disk":"` + pool + `/../outside/secret"`,
		"extra disk option":       `"import_disk":"` + pool + `/plain.qcow2,source.file=/x"`,
		"backing file":            `"import_disk":"` + pool + `/leak.qcow2"`,
		"backing file, two deep":  `"import_disk":"` + pool + `/deep.qcow2"`,
		"external data file":      `"import_disk":"` + pool + `/data.qcow2"`,
		"extent":                  `"import_disk":"` + pool + `/extent.vmdk"`,
		"remote backing file":     `"import_disk":"` + pool + `/remote.qcow2"`,
		"json backing file":       `"import_disk":"` + pool + `/json.qcow2"`,
		"ISO outside":             `"pool_path":"` + pool + `","iso_path":"` + outside + `/secret"`,
		"ISO link to the outside": `"pool_path":"` + pool + `","iso_path":"` + pool + `/link.iso"`,
		"remote ISO":              `"pool_path":"` + pool + `","iso_path":"http://192.0.2.1/a.iso"`,
		"pool path outside":       `"pool_path":"` + outside + `"`,
		"format option":           `"pool_path":"` + pool + `","disk_format":"raw,source.dev=/dev/sda"`,
		"bridge option":           `"pool_path":"` + pool + `","bridge":"br0,script=/x"`,
		"OS variant as an option": `"pool_path":"` + pool + `","os_variant":"--disk"`,
	} {
		if code := post(fields); code != http.StatusBadRequest {
			t.Errorf("%s: status %d", label, code)
		}
	}
	if got := calls(); got != "" {
		t.Fatalf("a refused VM was created:\n%s", got)
	}
	for _, fields := range []string{
		`"import_disk":"` + pool + `/plain.qcow2"`,
		`"import_disk":"` + pool + `/chain.qcow2"`,
		`"pool_path":"` + pool + `","iso_path":"` + pool + `/a.iso","os_variant":"debian11, debianbullseye"`,
		`"pool_path":"` + pool + `","disk_format":"raw","os_variant":"alpinelinux3.20"`,
	} {
		if code := post(fields); code != http.StatusOK {
			t.Errorf("%s: status %d", fields, code)
		}
	}
	if got := calls(); strings.Count(got, "virt-install ") != 4 || !strings.Contains(got, "--os-variant debian11 --disk") {
		t.Errorf("calls:\n%s", got)
	}
}

// Deleting a VM keeps its disk; a new VM of that name must not be put on it.
func TestVMCreateKeepsAnExistingDisk(t *testing.T) {
	pool, outside, calls := poolHost(t)
	// A dangling link counts as well: virt-install would create its target.
	if err := os.Symlink(filepath.Join(outside, "new"), filepath.Join(pool, "linked.raw")); err != nil {
		t.Fatal(err)
	}
	post := func(name, fields string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleVMCreate(w, httptest.NewRequest(http.MethodPost, "/vm-create",
			strings.NewReader(`{"name":"`+name+`","memory_mb":256,"vcpus":1,"disk_size_gb":1,`+fields+`}`)))
		return w
	}
	for name, format := range map[string]string{"plain": "qcow2", "linked": "raw"} {
		w := post(name, `"pool_path":"`+pool+`","disk_format":"`+format+`"`)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), pool+"/"+name+"."+format) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if got := calls(); got != "" {
		t.Fatalf("created on an existing disk:\n%s", got)
	}
	// Importing the disk on purpose is still possible.
	if w := post("plain", `"import_disk":"`+pool+`/plain.qcow2"`); w.Code != http.StatusOK {
		t.Errorf("import: %d %s", w.Code, w.Body)
	}
}

func TestChangeMediaAcceptsOnlyPoolFiles(t *testing.T) {
	pool, outside, calls := poolHost(t)
	insert := func(target, path string) bool {
		w := httptest.NewRecorder()
		handleChangeMedia(w, models.CommandRequest{Params: map[string]string{"media_action": "insert", "target": target, "path": path}}, "web")
		return strings.Contains(w.Body.String(), `"success":true`)
	}
	for _, c := range [][2]string{{"sda", outside + "/secret"}, {"sda", pool + "/link.iso"}, {"sda", "/dev/null"}, {"sda", pool}, {"--config", pool + "/a.iso"}} {
		if insert(c[0], c[1]) {
			t.Errorf("accepted %v", c)
		}
	}
	if got := calls(); got != "" {
		t.Fatalf("calls:\n%s", got)
	}
	if !insert("sda", pool+"/a.iso") || !strings.Contains(calls(), "change-media web sda "+pool+"/a.iso --insert") {
		t.Errorf("an ISO in the pool was not inserted: %s", calls())
	}
}

func TestEditVMAcceptsOnlyPlainValues(t *testing.T) {
	_, _, calls := poolHost(t)
	edit := func(key, value string) bool {
		w := httptest.NewRecorder()
		handleEditVM(w, models.CommandRequest{Params: map[string]string{key: value}}, "web")
		return strings.Contains(w.Body.String(), `"success":true`)
	}
	for key, value := range map[string]string{
		"boot_dev":    "hd'/></os><devices><disk type='block'><source dev='/dev/sda'/></disk></devices><os><boot dev='hd",
		"cpu_mode":    `host-model'/><x y='`,
		"video_model": "qxl'/><model type='vga",
		"vcpus":       "--guest",
	} {
		if edit(key, value) {
			t.Errorf("%s accepted %q", key, value)
		}
	}
	if got := calls(); got != "" {
		t.Fatalf("a refused edit changed the VM:\n%s", got)
	}
	for key, value := range map[string]string{"boot_dev": "cdrom", "cpu_mode": "host-passthrough", "video_model": "virtio", "vcpus": "2"} {
		if !edit(key, value) {
			t.Errorf("%s refused %q", key, value)
		}
	}
}

func TestEditVMKeepsTheConsolePassword(t *testing.T) {
	pool, _, _ := poolHost(t)
	file := filepath.Join(filepath.Dir(pool), "vm.xml")
	vm := "<domain><os><boot dev='hd'/></os><devices><graphics type='vnc' listen='0.0.0.0' passwd='secret1'/></devices></domain>"
	if err := os.WriteFile(file, []byte(vm), 0o600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handleEditVM(w, models.CommandRequest{Params: map[string]string{"boot_dev": "cdrom"}}, "web")
	if got, _ := os.ReadFile(file); string(got) != strings.Replace(vm, "'hd'", "'cdrom'", 1) {
		t.Errorf("definition after the edit:\n%s", got)
	}
	if strings.Contains(w.Body.String(), "secret1") {
		t.Errorf("the answer shows the password: %s", w.Body)
	}
}

func TestChangeMediaOfARunningAndAStoppedVM(t *testing.T) {
	pool, _, calls := poolHost(t)
	want := ""
	for _, state := range []string{"shut off", "running", "paused"} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(pool), "state"), []byte(state+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		scope := " --config --live\n"
		if state == "shut off" {
			// Then it looks whether the VM is saved, and says so.
			scope = " --config\nvirsh dominfo web\n"
		}
		for _, params := range []map[string]string{{"media_action": "eject"}, {"media_action": "insert", "path": pool + "/a.iso"}} {
			params["target"] = "sda"
			w := httptest.NewRecorder()
			handleChangeMedia(w, models.CommandRequest{Params: params}, "web")
			if !strings.Contains(w.Body.String(), `"success":true`) {
				t.Errorf("%s, %s: %s", state, params["media_action"], w.Body)
			}
		}
		want += "virsh change-media web sda --eject" + scope + "virsh change-media web sda " + pool + "/a.iso --insert" + scope
	}
	if got := calls(); got != want {
		t.Errorf("calls:\n%swant:\n%s", got, want)
	}
}

func TestEditVMRefusesBeforeItChangesAnything(t *testing.T) {
	pool, _, calls := poolHost(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(pool), "state"), []byte("running\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, params := range []map[string]string{
		{"vcpus": "2", "autostart": "true", "cpu_mode": "host-model"},
		{"vcpus": "2", "mem_mb": "1G"},
		{"vcpus": "2", "mem_mb": "0"},
	} {
		w := httptest.NewRecorder()
		handleEditVM(w, models.CommandRequest{Params: params}, "web")
		if !strings.Contains(w.Body.String(), `"success":false`) {
			t.Errorf("%v: %s", params, w.Body)
		}
	}
	if got := calls(); got != "" {
		t.Errorf("a refused edit changed the VM:\n%s", got)
	}
}

// libvirt takes the edits of the definition as a whole, or none of them. They
// come first, so an error there leaves the VM as it was.
func TestEditVMSaysWhatItChangedBeforeAnError(t *testing.T) {
	pool, _, calls := poolHost(t)
	dir := filepath.Dir(pool)
	edit := func(params map[string]string) string {
		w := httptest.NewRecorder()
		handleEditVM(w, models.CommandRequest{Params: params}, "web")
		if !strings.Contains(w.Body.String(), `"success":false`) {
			t.Errorf("%v: %s", params, w.Body)
		}
		return w.Body.String()
	}
	if err := os.WriteFile(filepath.Join(dir, "refused"), []byte("autostart"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := edit(map[string]string{"vcpus": "2", "video_model": "virtio", "autostart": "true"}); !strings.Contains(got, "changed before this error: video_model=virtio") || !strings.Contains(got, "vcpus=2") {
		t.Error(got)
	}
	before := calls()
	if err := os.WriteFile(filepath.Join(dir, "vm.xml"), []byte("<domain><os/><devices><disk><boot order='1'/></disk></devices></domain>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := edit(map[string]string{"vcpus": "2", "boot_dev": "cdrom"}); !strings.Contains(got, "sets the boot order on its disks") || strings.Contains(got, "changed before") {
		t.Error(got)
	}
	if got := calls(); got != before {
		t.Errorf("a refused edit changed the VM:\n%s", got)
	}
}

func TestReasonOfAFailedVirtInstall(t *testing.T) {
	for output, want := range map[string]string{
		"WARNING  \n--osinfo/--os-variant OS name is required, but no value was\nset or detected.\n\nThis is now a fatal error.\n" +
			"WARNING  VIRTINSTALL_OSINFO_DISABLE_REQUIRE set. Skipping fatal error.\n\nStarting install...\n\rRemoving disk 'web.qcow2'  | 00:00     \n" +
			"ERROR    Cannot get interface MTU on 'br9': No such device\nDomain installation does not appear to have been successful.\nIf it was, you can restart your domain": "Cannot get interface MTU on 'br9': No such device",
		"ERROR    Validating install media failed:\nno such file": "Validating install media failed:\nno such file",
		"virt-install: error: unrecognized arguments: --pxe":      "virt-install: error: unrecognized arguments: --pxe",
	} {
		if got := virtInstallError(output); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	fakeTools(t, map[string]string{"virt-install": "echo 'WARNING  OS name is required'; echo 'ERROR    no such device'; exit 1"})
	w := httptest.NewRecorder()
	handleVMCreate(w, httptest.NewRequest("POST", "/vm-create", strings.NewReader(`{"name":"no-such-vm-web","memory_mb":512,"vcpus":1,"disk_size_gb":1}`)))
	if !strings.Contains(w.Body.String(), `"error":"no such device"`) {
		t.Errorf("answer %d %s", w.Code, w.Body)
	}
}
