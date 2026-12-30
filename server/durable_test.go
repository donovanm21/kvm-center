package main

import (
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/durable"
)

// The server does not start with an empty key, and nobody can make the lost one
// again: hosts and guests trust it.
func TestKeysAreOnTheDiskBeforeTheyAreUsed(t *testing.T) {
	synced := map[string]string{}
	t.Cleanup(func() { durable.Sync = (*os.File).Sync })
	durable.Sync = func(f *os.File) error {
		b, err := os.ReadFile(f.Name())
		synced[strings.TrimSuffix(f.Name(), ".tmp")] = string(b)
		return err
	}
	dir := t.TempDir()
	signer, err := EnsureGrantSigner(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signer.Rotate(); err != nil {
		t.Fatal(err)
	}
	ca, err := EnsureClusterCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	ca.mu.Lock()
	err = ca.recordIssued(issuedCert{Serial: big.NewInt(7).Text(16), NotAfter: time.Now().Add(time.Hour)})
	ca.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.Revoke("7"); err != nil {
		t.Fatal(err)
	}
	if err := GenerateSelfSigned(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) < 10 {
		t.Fatalf("%v, %d files", err, len(files))
	}
	for _, f := range files {
		path := filepath.Join(dir, f.Name())
		if b, err := os.ReadFile(path); err != nil || string(b) != synced[path] {
			t.Errorf("%s: %v, on the disk: %q", f.Name(), err, synced[path])
		}
	}
}
