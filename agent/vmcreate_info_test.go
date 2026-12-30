package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The pool's path comes out of XML, and may have characters that mean something
// to XML or to a search pattern.
func TestCreateFormWithASpecialPoolPath(t *testing.T) {
	dir := t.TempDir()
	pool := filepath.Join(dir, "R&D [old]")
	for _, f := range []string{"a.iso", "B.ISO", "disk.qcow2", ".hidden.iso"} {
		if err := os.MkdirAll(pool, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pool, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	virsh := `#!/bin/sh
case $1 in
pool-list) echo rd ;;
pool-dumpxml) echo "<pool type='dir'><name>rd</name><source><path>/wrong</path></source><target><path>` + strings.ReplaceAll(pool, "&", "&amp;") + `</path></target></pool>" ;;
*) exit 1 ;;
esac
`
	for name, script := range map[string]string{"virsh": virsh, "virt-install": "#!/bin/sh\nexit 1\n", "ip": "#!/bin/sh\nexit 1\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	w := httptest.NewRecorder()
	handleVMCreateInfo(w, httptest.NewRequest("GET", "/vm-create-info", nil))
	var got struct {
		Pools []struct{ Name, Path string }
		ISOs  []string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Pools) != 1 || got.Pools[0].Path != pool {
		t.Errorf("pools: %+v", got.Pools)
	}
	if want := []string{filepath.Join(pool, "B.ISO"), filepath.Join(pool, "a.iso")}; !reflect.DeepEqual(got.ISOs, want) {
		t.Errorf("ISOs: %q, want %q", got.ISOs, want)
	}
}
