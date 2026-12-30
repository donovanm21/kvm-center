package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"kvm-center/internal/durable"
)

// The new program replaces the old one, so its content must be on the disk
// before: after a power cut an empty agent would not start any more.
func TestNewAgentIsOnTheDiskBeforeItReplacesTheOldOne(t *testing.T) {
	synced := recordSync(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("new agent")) }))
	defer srv.Close()
	path, _, _, err := downloadAgent(srv.URL, t.TempDir())
	if err != nil || synced[path] != "new agent" {
		t.Errorf("%v, on the disk: %q", err, synced)
	}

	key := filepath.Join(t.TempDir(), "server-key.pem")
	if err := replaceFile(key, []byte("key"), 0o400, false, 0, 0); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 2 {
		t.Errorf("the migration key was not synced: %q", synced)
	}
}

// recordSync returns the content of each file when it was synced.
func recordSync(t *testing.T) map[string]string {
	t.Helper()
	synced := map[string]string{}
	t.Cleanup(func() { durable.Sync = (*os.File).Sync })
	durable.Sync = func(f *os.File) error {
		b, err := os.ReadFile(f.Name())
		synced[f.Name()] = string(b)
		return err
	}
	return synced
}
