package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestKeysOfNewHostsArriveSoon(t *testing.T) {
	if migratorRefreshTick > time.Minute {
		t.Errorf("a new host waits up to %s until the others accept it", migratorRefreshTick)
	}
	ended, end := 0, endMigratorSessions
	t.Cleanup(func() { endMigratorSessions = end })
	endMigratorSessions = func() error { ended++; return nil }
	answer := "key of host 1\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(answer)) }))
	defer server.Close()
	dir := t.TempDir()
	keys, known := migratorAuthorizedKeysPath, knownHostsPath
	t.Cleanup(func() { migratorAuthorizedKeysPath, knownHostsPath = keys, known })
	migratorAuthorizedKeysPath, knownHostsPath = filepath.Join(dir, "authorized_keys"), filepath.Join(dir, "known_hosts")

	for path, f := range map[string]struct {
		pull func(string) error
		mode os.FileMode
	}{migratorAuthorizedKeysPath: {pullMigratorAuthorizedKeys, 0o600}, knownHostsPath: {pullKnownHosts, 0o644}} {
		check := func(want string) os.FileInfo {
			t.Helper()
			if err := f.pull(server.URL); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != want {
				t.Fatalf("%s: %q %v, want %q", path, got, err, want)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != f.mode {
				t.Fatal(info.Mode(), err)
			}
			return info
		}
		answer = "key of host 1\n"
		first := check(answer)
		if !os.SameFile(first, check(answer)) {
			t.Error("written again without a change")
		}
		answer += "key of host 2\n"
		check(answer)
		answer = "" // the server knows none
		check("key of host 1\nkey of host 2\n")
	}
	if ended != 0 {
		t.Error("SSH sessions ended although no host lost its key")
	}
	answer = "key of host 2\n" // host 1 was revoked
	for range 2 {
		if err := pullMigratorAuthorizedKeys(server.URL); err != nil || ended != 1 {
			t.Errorf("open SSH sessions ended %d times: %v", ended, err)
		}
	}
}
