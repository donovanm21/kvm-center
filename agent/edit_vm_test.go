package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

func TestEditOfTheFirstBootDevice(t *testing.T) {
	pool, _, _ := poolHost(t)
	file := filepath.Join(filepath.Dir(pool), "vm.xml")
	for _, c := range [][3]string{
		{"network hd", "hd", "hd network"},
		{"network hd", "cdrom", "cdrom hd"},
		{"hd cdrom", "hd", "hd cdrom"},
	} {
		var boot string
		for dev := range strings.FieldsSeq(c[0]) {
			boot += "<boot dev='" + dev + "'/>"
		}
		if err := os.WriteFile(file, []byte("<domain><os>"+boot+"</os></domain>"), 0o600); err != nil {
			t.Fatal(err)
		}
		if before, vm := strings.Fields(c[0])[0], collectPostEditFields("web", map[string]string{"boot_dev": ""}); vm["boot_dev"] != before {
			t.Errorf("%s: shown as %v", c[0], vm["boot_dev"])
		}
		w := httptest.NewRecorder()
		handleEditVM(w, models.CommandRequest{Params: map[string]string{"boot_dev": c[1]}}, "web")
		raw, _ := os.ReadFile(file)
		got := strings.NewReplacer("<domain><os>", "", "</os></domain>", "", "<boot dev='", "", "'/>", " ").Replace(string(raw))
		if strings.TrimSpace(got) != c[2] || !strings.Contains(w.Body.String(), `"boot_dev":"`+c[1]+`"`) {
			t.Errorf("%s with %s first: %s; %s", c[0], c[1], got, w.Body)
		}
	}
}

// libvirt lowers currentMemory together with memory, and refuses both when the VM has NUMA cells.
func TestRefusedMemoryEditChangesNothing(t *testing.T) {
	pool, _, calls := poolHost(t)
	dir := filepath.Dir(pool)
	for name, data := range map[string]string{"refused": "setmaxmem", "vm.xml": "<domain><memory unit='KiB'>524288</memory></domain>"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	handleEditVM(w, models.CommandRequest{Params: map[string]string{"mem_mb": "384"}}, "web")
	if !strings.Contains(w.Body.String(), `"success":false`) || calls() != "" {
		t.Errorf("%s; calls: %s", w.Body, calls())
	}
}
