package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The file that is left when the other one was lost may be the operator's own
// certificate or key.
func TestSelfSignedPairKeepsAFileThatIsLeft(t *testing.T) {
	for _, tc := range []struct{ lost, left string }{{"server.crt", "server.key"}, {"server.key", "server.crt"}} {
		dir := t.TempDir()
		left := filepath.Join(dir, tc.left)
		if err := os.WriteFile(left, []byte("the operator's"), 0o600); err != nil {
			t.Fatal(err)
		}
		crt, key := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
		if err := EnsureSelfSigned(crt, key); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(left + ".old"); err != nil || string(b) != "the operator's" {
			t.Errorf("without %s, %s was lost: %q %v", tc.lost, tc.left, b, err)
		}
		if _, err := NewCertReloader(crt, key).CurrentCert(); err != nil {
			t.Errorf("without %s, the new pair does not load: %v", tc.lost, err)
		}
		if fi, err := os.Stat(key); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("the key's mode is %v (%v)", fi.Mode(), err)
		}
	}
}
