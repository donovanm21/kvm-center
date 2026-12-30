package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// fakeTools puts scripts with these names first in PATH.
func fakeTools(t *testing.T, scripts map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestCreateSaysThatAutostartCouldNotBeSet(t *testing.T) {
	for script, want := range map[string]string{
		"exit 0": "",
		"echo 'error: Failed to mark domain web as autostarted' >&2; exit 1": "error: Failed to mark domain web as autostarted",
	} {
		fakeTools(t, map[string]string{"virt-install": "exit 0", "virsh": script})
		w := httptest.NewRecorder()
		handleVMCreate(w, httptest.NewRequest("POST", "/vm-create", strings.NewReader(
			`{"name":"web","memory_mb":512,"vcpus":1,"disk_size_gb":1,"bridge":"br0","autostart":true}`)))
		var got struct {
			Success bool
			Warning string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if !got.Success || (want == "") != (got.Warning == "") || !strings.Contains(got.Warning, want) {
			t.Errorf("virsh %q: %+v, want the warning %q", script, got, want)
		}
	}
}

func TestMemoryEditShowsTheErrorOfVirsh(t *testing.T) {
	fakeTools(t, map[string]string{"virsh": `case $1 in
domstate) echo running ;;
dominfo) echo "Max memory:     1048576 KiB" ;;
dumpxml) echo "<domain><memory unit='KiB'>1048576</memory></domain>" ;;
setmem) echo "error: Requested operation is not valid: cannot do that" >&2; exit 1 ;;
esac`})
	w := httptest.NewRecorder()
	handleEditVM(w, models.CommandRequest{Params: map[string]string{"mem_mb": "512"}}, "web")
	if got := w.Body.String(); !strings.Contains(got, "Requested operation is not valid: cannot do that") {
		t.Errorf("answer: %s", got)
	}
}
