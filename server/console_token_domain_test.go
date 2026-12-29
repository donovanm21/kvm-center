package main

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"kvm-center/internal/agentauth"
)

// Console tokens and command signatures share one HMAC key. A console token
// must never double as a command signature for host|METHOD|PATH.
func TestConsoleTokenCannotForgeCommandSignature(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	t.Cleanup(func() { s.saveWG.Wait() })
	secret := s.GetOrCreateConsoleSecret()
	for _, tc := range []struct{ host, vm string }{
		{"hv01", http.MethodPost + "|/command"},
		{"hv01|" + http.MethodPost, "/command"},
	} {
		token, exp, nonce, err := s.SignConsoleToken(tc.host, tc.vm)
		if err == nil {
			t.Errorf("minted a console token for host=%q vm=%q", tc.host, tc.vm)
		}
		if agentauth.Verify(secret, "hv01", http.MethodPost, "/command", token, strconv.FormatInt(exp, 10), nonce, time.Now()) == nil {
			t.Errorf("console token for host=%q vm=%q verifies as POST /command on hv01", tc.host, tc.vm)
		}
	}
	if token, _, _, err := s.SignConsoleToken("hv01", "ordinary-vm"); err != nil || token == "" {
		t.Fatalf("ordinary console token refused: %v", err)
	}
}
