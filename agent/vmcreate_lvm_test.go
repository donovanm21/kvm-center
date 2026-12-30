package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The volumes of an LVM pool are devices, without a format or an extension.
func TestVMCreateOnALogicalPool(t *testing.T) {
	pool, _, calls := poolHost(t)
	bin := filepath.Join(filepath.Dir(pool), "bin")
	virsh, err := os.ReadFile(filepath.Join(bin, "virsh"))
	if err != nil {
		t.Fatal(err)
	}
	install, err := os.ReadFile(filepath.Join(bin, "virt-install"))
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"virsh": strings.Replace(string(virsh), "type='dir'", "type='logical'", 1),
		"virt-install": strings.Replace(string(install), "\n", `
case "$*" in *,format=*) echo "ERROR    Error: --disk: Format attribute not supported for this volume type"; exit 1 ;; esac
`, 1),
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pool, "taken"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	post := func(name, format string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleVMCreate(w, httptest.NewRequest(http.MethodPost, "/vm-create",
			strings.NewReader(`{"name":"`+name+`","memory_mb":256,"vcpus":1,"disk_size_gb":3,"pool_path":"`+pool+`/"`+format+`}`)))
		return w
	}
	for name, format := range map[string]string{"web": "", "db": `,"disk_format":"raw"`} {
		if w := post(name, format); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if got := calls(); !strings.Contains(got, "--disk path="+pool+"/"+name+",size=3,bus=virtio") {
			t.Errorf("calls:\n%s", got)
		}
	}
	// A volume that a deleted VM left is not used for the new one.
	if w := post("taken", ""); w.Code != http.StatusConflict {
		t.Errorf("existing volume: %d %s", w.Code, w.Body)
	}
}
