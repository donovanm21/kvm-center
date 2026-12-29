package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"kvm-center/internal/downloadkey"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// A guest that knows only the first key must reach the current one from what
// the server publishes, also after restarts of the server.
func TestGuestToolDownloadsAreSignedAcrossKeyChanges(t *testing.T) {
	ca, dir := t.TempDir(), t.TempDir()
	t.Setenv("KVM_CENTER_DOWNLOADS_DIR", dir)
	const name = "kvm-tools-windows-amd64.exe"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	signer, err := EnsureGrantSigner(ca)
	if err != nil {
		t.Fatal(err)
	}
	signGuestToolBinaries(dir, signer)
	const agent = "kvm-center-agent-amd64"
	if err := os.WriteFile(filepath.Join(dir, agent), []byte("agent"), 0o644); err != nil {
		t.Fatal(err)
	}
	signAgentBinaries(dir, signer)
	first := signer.PublicKey()

	check := func(when string) {
		t.Helper()
		w := httptest.NewRecorder()
		handleGrantPubKey(signer)(w, httptest.NewRequest("GET", "/api/migrations/grant-pubkey", nil))
		var reply struct {
			Pubkey    string                 `json:"pubkey_hex"`
			Rotations []downloadkey.Rotation `json:"rotations"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		current, err := downloadkey.ParseKey(reply.Pubkey)
		if err != nil {
			t.Fatal(err)
		}
		key, err := downloadkey.Follow(first, current, reply.Rotations)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		var m downloadkey.Manifest
		b, err := os.ReadFile(filepath.Join(dir, name+".sig"))
		if err != nil || json.Unmarshal(b, &m) != nil {
			t.Fatalf("%s: manifest: %v", when, err)
		}
		digest := sha256.Sum256([]byte("binary"))
		if err := m.Check(key, name, digest[:]); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		var a struct {
			Sig []byte `json:"sig"`
		}
		b, err = os.ReadFile(filepath.Join(dir, agent+".sig"))
		digest = sha256.Sum256([]byte("agent"))
		if err != nil || json.Unmarshal(b, &a) != nil || !ed25519.Verify(current, digest[:], a.Sig) {
			t.Fatalf("%s: the agent is not signed with the current key: %v", when, err)
		}
	}
	check("before a change")
	for range 2 {
		w := httptest.NewRecorder()
		handleGrantSignerRotate(newTestStore(t), signer)(w, httptest.NewRequest("POST", "/api/ca/rotate-grant-signer", nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		check("after a change")
		if signer, err = EnsureGrantSigner(ca); err != nil {
			t.Fatal(err)
		}
		check("after a restart")
	}
}
