package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"kvm-center/internal/downloadkey"
	"kvm-center/internal/models"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type keyServer struct {
	*httptest.Server
	key       ed25519.PrivateKey
	rotations []downloadkey.Rotation
	requests  int
	digest    []byte
}

func newKeyServer(t *testing.T) *keyServer {
	t.Helper()
	_, key, _ := ed25519.GenerateKey(nil)
	s := &keyServer{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/migrations/grant-pubkey", func(w http.ResponseWriter, _ *http.Request) {
		s.requests++
		json.NewEncoder(w).Encode(map[string]any{"pubkey_hex": hex.EncodeToString(s.key.Public().(ed25519.PublicKey)), "rotations": s.rotations})
	})
	mux.HandleFunc("/downloads/kvm-center-agent-amd64.sig", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(agentBinaryManifest{SHA256: hex.EncodeToString(s.digest), Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(s.key, s.digest))})
	})
	s.Server = httptest.NewServer(mux)
	reset := func() {
		grantPubKeyMu.Lock()
		grantPubKey, grantPrevPubKey, grantPrevUntil = nil, nil, time.Time{}
		grantPubKeyMu.Unlock()
	}
	reset()
	t.Cleanup(func() { s.Close(); reset() })
	return s
}

func (s *keyServer) changeKey(introduce bool) {
	pub, next, _ := ed25519.GenerateKey(nil)
	if introduce {
		s.rotations = append(s.rotations, downloadkey.SignRotation(s.key, pub))
	}
	s.key = next
}

func (s *keyServer) grant() string {
	payload, _ := json.Marshal(models.MigrationGrant{ID: "g", ExpiresAt: time.Now().Add(time.Minute).Unix()})
	wire, _ := json.Marshal(models.SignedGrant{Payload: payload, Signature: ed25519.Sign(s.key, payload)})
	return base64.StdEncoding.EncodeToString(wire)
}

// The agent asks for the key once and may run for months after that.
func TestAgentFollowsAKeyChangeWithoutARestart(t *testing.T) {
	s := newKeyServer(t)
	digest := sha256.Sum256([]byte("agent"))
	s.digest = digest[:]
	for i := range 3 {
		if _, err := verifyServerGrant(s.URL, s.grant()); err != nil {
			t.Fatalf("grant after %d key changes: %v", i, err)
		}
		s.changeKey(true)
		if err := verifyDownloadedBinary(s.URL, "amd64", s.digest); err != nil {
			t.Fatalf("agent update after %d key changes: %v", i+1, err)
		}
		s.changeKey(true)
	}
}

func TestAgentRefusesAKeyThatWasNotIntroduced(t *testing.T) {
	s := newKeyServer(t)
	digest := sha256.Sum256([]byte("agent"))
	s.digest = digest[:]
	if _, err := verifyServerGrant(s.URL, s.grant()); err != nil {
		t.Fatal(err)
	}
	known := ensureGrantPubKey(s.URL)
	s.changeKey(false)
	if _, err := verifyServerGrant(s.URL, s.grant()); err == nil {
		t.Error("grant accepted")
	}
	if err := verifyDownloadedBinary(s.URL, "amd64", s.digest); err == nil {
		t.Error("agent update accepted")
	}
	if !ensureGrantPubKey(s.URL).Equal(known) {
		t.Error("the known key was replaced")
	}
	before := s.requests
	if _, err := verifyServerGrant(s.URL, "not a grant"); err == nil || s.requests != before {
		t.Error("an unreadable grant asked the server for its key")
	}
}
