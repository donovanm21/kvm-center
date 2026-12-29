package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Console access tokens. The server (which has the user's session
// and vm.console permission) mints an HMAC-signed short-lived token
// that the agent verifies before upgrading the WebSocket to VNC —
// prevents direct LAN access to the agent's :8081 console endpoint.
//
// Token shape: base64url(HMAC-SHA256(secret, "host|vm|exp|nonce")).
// URL carries token+exp (unix seconds)+nonce; agent requires a
// valid signature, exp > now, and a fresh nonce.
//
// Secret distribution: server generates once, persists in the store,
// and ships to agents inside replies to certified telemetry only (see
// telemetry_identity.go).

const consoleTokenTTL = 5 * time.Minute

// GetOrCreateConsoleSecret returns the HMAC secret used to sign console
// tokens, generating one on first access. Hex-encoded for JSON friendliness.
func (s *Store) GetOrCreateConsoleSecret() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.consoleSecret != "" {
		return s.consoleSecret
	}
	secret, err := newConsoleSecret()
	if err != nil {
		// Cannot realistically happen on any supported OS; if it does,
		// the entropy source is broken and we can't safely mint console
		// tokens. Fatalf hard-stops the process — better an obvious
		// crash at boot than silently serving unsigned consoles.
		log.Fatalf("console-secret: rand.Read failed (entropy broken): %v", err)
	}
	s.consoleSecret = secret
	s.AsyncSave()
	return s.consoleSecret
}

func newConsoleSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// SignConsoleToken mints a 5-minute token authorising the given VM on
// the given host. Called from the /api/vms/console-token handler after
// RBAC has confirmed the user carries vm.console.
//
// Command signatures use the same key over "host|METHOD|PATH|exp|nonce"
// (internal/agentauth), so a "|" in either name could turn a console token
// into a valid command signature. Such names are refused.
func (s *Store) SignConsoleToken(hostID, vmName string) (token string, expUnix int64, nonce string, err error) {
	if strings.Contains(hostID, "|") || strings.Contains(vmName, "|") {
		return "", 0, "", errors.New(`host and VM names must not contain "|"`)
	}
	secret := s.agentSigningSecret()
	expUnix = time.Now().Add(consoleTokenTTL).Unix()
	nb := make([]byte, 12)
	_, _ = rand.Read(nb)
	nonce = base64.RawURLEncoding.EncodeToString(nb)
	mac := hmacDigest(secret, hostID, vmName, expUnix, nonce)
	return mac, expUnix, nonce, nil
}

// hmacDigest is the shared signing routine used by both the server
// (to mint) and would be used by the agent (to verify) — agent has its
// own copy since the server and agent don't share packages, but both
// MUST produce byte-identical output for the same inputs.
func hmacDigest(secret, hostID, vmName string, exp int64, nonce string) string {
	h := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(h, "%s|%s|%d|%s", hostID, vmName, exp, nonce)
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// handleConsoleToken — POST /api/vms/console-token?host=<id>&vm=<name>
// Returns {url, token, exp, nonce}. The SPA opens url in a popup; the
// agent verifies the signature before serving anything.
func handleConsoleToken(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		hostID := r.URL.Query().Get("host")
		vmName := r.URL.Query().Get("vm")
		if hostID == "" || vmName == "" {
			writeError(w, http.StatusBadRequest, "host and vm query params required")
			return
		}
		// Global feature gate: keep parity with how /api/command honours
		// disable_console; refuse to mint tokens when consoles are off.
		if featureBlocked(w, store, "console", "remote console") {
			return
		}
		h := store.GetHost(hostID)
		if h == nil || h.IP == "" {
			writeError(w, http.StatusNotFound, "host not found or no IP")
			return
		}
		port := h.AgentPort
		if port == 0 {
			port = 8081
		}
		token, exp, nonce, err := store.SignConsoleToken(hostID, vmName)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		// The token opens the console at the agent, past the server.
		audit(store, r, AuditConsoleOpen, "vm/"+vmName, map[string]string{"host_id": hostID, "route": "agent"}, true, "")

		consoleURL := fmt.Sprintf("http://%s:%d/console/%s?token=%s&exp=%d&nonce=%s",
			h.IP, port, url.PathEscape(vmName),
			url.QueryEscape(token), exp, url.QueryEscape(nonce))
		log.Printf("console-token: minted for vm=%s host=%s exp=%d", vmName, hostID, exp)
		writeJSON(w, http.StatusOK, map[string]any{
			"url":   consoleURL,
			"token": token,
			"exp":   exp,
			"nonce": nonce,
		})
	}
}

// Harmless helper for unit-testing the token string format — used when
// we add agent-side verification tests.
func encodeConsoleTokenParams(token string, exp int64, nonce string) string {
	v := url.Values{}
	v.Set("token", token)
	v.Set("exp", fmt.Sprintf("%d", exp))
	v.Set("nonce", nonce)
	return v.Encode()
}
