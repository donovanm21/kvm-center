package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/durable"
)

// After a power cut an empty program would not start any more, and an empty key
// file would make the guest refuse every update.
func TestUpdateIsOnTheDiskBeforeItIsUsed(t *testing.T) {
	synced := map[string]string{}
	t.Cleanup(func() { durable.Sync = (*os.File).Sync })
	durable.Sync = func(f *os.File) error {
		b, err := os.ReadFile(f.Name())
		synced[f.Name()] = string(b)
		return err
	}
	key := useKeyFile(t)
	s := newUpdateServer(t)
	rememberServerKey(s.URL)
	path := filepath.Join(t.TempDir(), "kvm-tools.new")
	if err := downloadUpdate(s.URL, s.URL+"/binary", path); err != nil {
		t.Fatal(err)
	}
	if synced[path] != "new kvm-tools" || len(strings.TrimSpace(synced[key+".new"])) != 64 {
		t.Errorf("on the disk: %q", synced)
	}
}
