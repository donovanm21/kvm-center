package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func restoreSecretBoxKey(t *testing.T) {
	t.Helper()
	t.Setenv("KVM_CENTER_DATA_KEY", "")
	previous := secretBoxKey
	t.Cleanup(func() { secretBoxKey = previous })
}

func TestSecretBoxKeySurvivesRestart(t *testing.T) {
	restoreSecretBoxKey(t)
	dir := t.TempDir()
	if err := loadSecretBox(dir); err != nil {
		t.Fatal(err)
	}
	sealed, err := EncryptSecret("synthetic")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, secretKeyFileName)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v, %v; want mode 0600", info, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("temporary files left behind: %v", entries)
	}

	// An editor or a copied secret often adds whitespace; the key is intact.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("  "+string(raw)+" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretBoxKey = nil
	if err := loadSecretBox(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := DecryptSecret(sealed); err != nil || got != "synthetic" {
		t.Fatalf("after restart: %q, %v", got, err)
	}
}

// Replacing a damaged key would make every stored secret unreadable for good,
// and destroy whatever could still be recovered from the file.
func TestSecretBoxNeverReplacesExistingKey(t *testing.T) {
	short := base64.StdEncoding.EncodeToString([]byte("too short"))
	for name, content := range map[string]string{"empty": "", "not base64": "!!!", "wrong length": short} {
		t.Run(name, func(t *testing.T) {
			restoreSecretBoxKey(t)
			dir := t.TempDir()
			path := filepath.Join(dir, secretKeyFileName)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			err := loadSecretBox(dir)
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("error = %v, want one naming %s", err, path)
			}
			if content != "" && strings.Contains(err.Error(), content) {
				t.Fatal("error message contains the key material")
			}
			if got, _ := os.ReadFile(path); string(got) != content {
				t.Fatalf("key file was changed to %q", got)
			}
		})
	}

	t.Run("unreadable", func(t *testing.T) {
		restoreSecretBoxKey(t)
		dir := t.TempDir()
		path := filepath.Join(dir, secretKeyFileName)
		if err := os.Mkdir(path, 0o700); err != nil { // reading a directory fails for root too
			t.Fatal(err)
		}
		if err := loadSecretBox(dir); err == nil || !strings.Contains(err.Error(), "read") {
			t.Fatalf("error = %v, want a read error", err)
		}
	})
}
