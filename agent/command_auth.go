package main

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"kvm-center/internal/agentauth"
)

// Command-channel authentication (C1). The server signs every request with the
// shared fleet console secret (see internal/agentauth and console_auth.go);
// this middleware verifies that signature on every route that only the server
// calls, also on those that only read: they show VM screens and host paths.
//
// What is enforced follows the server's telemetry reply (`command_auth: true`
// and `command_auth_version`). This makes the rollout lockout-proof: a
// freshly-upgraded agent enforces as soon as it learns the server is
// signing, and the version is persisted so a restarted agent enforces from boot
// (no open window). An older server that doesn't sign never sets it,
// so it can never lock itself out.

const commandAuthStateFile = "/var/lib/kvm-center-agent/command-auth-active"

// commandAuthVersion is the signature the server has advertised: 0 until it
// says that it signs at all, 1 for host, method and path, 2 for the whole
// request. At 0 the agent accepts unsigned commands so a server-first rollout
// never breaks.
var commandAuthVersion atomic.Int32

// SetCommandAuthVersion records how the server signs command requests,
// persisting it so a restart enforces immediately. Called from the
// telemetry-reply parser.
func SetCommandAuthVersion(version int) {
	if commandAuthVersion.Swap(int32(version)) == int32(version) {
		return // unchanged
	}
	_ = os.MkdirAll(filepath.Dir(commandAuthStateFile), 0o755)
	if version > 0 {
		_ = os.WriteFile(commandAuthStateFile, []byte(strconv.Itoa(version)), 0o600)
		log.Printf("command-auth: server signs its requests (version %d) — enforcing signatures", version)
	} else {
		_ = os.Remove(commandAuthStateFile)
		log.Printf("command-auth: server no longer signs command requests — accepting unsigned (kill-switch?)")
	}
}

// LoadCachedCommandAuthActive rehydrates the enforcement state at startup so a
// restarted agent enforces from boot rather than waiting for the first
// telemetry tick.
func LoadCachedCommandAuthActive() {
	b, err := os.ReadFile(commandAuthStateFile)
	if os.IsNotExist(err) {
		return
	}
	// The file alone means that the server signs, whatever is in it.
	version, _ := strconv.Atoi(string(b))
	commandAuthVersion.Store(int32(max(1, min(version, agentauth.Version))))
}

// maxCommandBody is far above any command. Uploads are not read here.
const maxCommandBody = 16 << 20

// usedNonces holds the nonces of accepted requests until they expire.
var (
	usedNonces   = map[string]time.Time{}
	usedNoncesMu sync.Mutex
)

// firstUse reports whether nonce was not used before, and remembers it.
func firstUse(nonce, exp string, now time.Time) bool {
	usedNoncesMu.Lock()
	defer usedNoncesMu.Unlock()
	for n, until := range usedNonces {
		if now.After(until) {
			delete(usedNonces, n)
		}
	}
	if _, used := usedNonces[nonce]; used {
		return false
	}
	unix, _ := strconv.ParseInt(exp, 10, 64) // verified with the signature
	usedNonces[nonce] = time.Unix(unix+1, 0) // valid during its last second
	return true
}

// verifyCommandAuth checks the signature of r with one secret. A request with
// the newer signature is judged by it even before the server advertised it.
func verifyCommandAuth(secret, host string, r *http.Request, now time.Time) error {
	exp, nonce := r.Header.Get(agentauth.HeaderExp), r.Header.Get(agentauth.HeaderNonce)
	if commandAuthVersion.Load() < 2 && r.Header.Get(agentauth.HeaderRequest) == "" {
		return agentauth.Verify(secret, host, r.Method, r.URL.Path, r.Header.Get(agentauth.HeaderAuth), exp, nonce, now)
	}
	return agentauth.VerifyRequest(secret, host, r.Method, r.URL.RequestURI(), r.Header.Get(agentauth.HeaderRequest), exp, nonce, r.Header.Get(agentauth.HeaderBody), now)
}

// checkSignedRequest checks what a valid signature leaves open: that the body
// is the signed one and that the request is not a repeated one.
func checkSignedRequest(w http.ResponseWriter, r *http.Request, now time.Time) error {
	digest := r.Header.Get(agentauth.HeaderBody)
	if r.Header.Get(agentauth.HeaderRequest) == "" {
		return nil // version 1
	}
	if digest == agentauth.Streamed {
		if r.URL.Path != agentauth.UploadPath {
			return errors.New("body is not signed")
		}
	} else {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCommandBody))
		if err != nil {
			return err
		}
		if agentauth.BodyDigest(body) != digest {
			return errors.New("body does not match its signature")
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	// Go's HTTP client may repeat a read by itself when a connection breaks.
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !firstUse(r.Header.Get(agentauth.HeaderNonce), r.Header.Get(agentauth.HeaderExp), now) {
		return errors.New("request was used before")
	}
	return nil
}

// requireCommandAuth wraps a handler with command-channel auth.
// When enforcement isn't active it passes through (back-compat). When active
// it verifies the request signature against the current console secret (with
// the post-rotation previous-secret grace), failing closed otherwise.
func requireCommandAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if commandAuthVersion.Load() == 0 {
			next(w, r)
			return
		}
		secret, prev, prevUntil, host := consoleSecretsSnapshot()
		if secret == "" {
			// Active but we have no secret yet — fail closed. In practice a
			// host only receives commands after it has appeared via
			// telemetry, which is the same reply that carries the secret.
			http.Error(w, "command auth required: agent has no secret yet", http.StatusServiceUnavailable)
			return
		}
		now := time.Now()
		err := verifyCommandAuth(secret, host, r, now)
		// Tolerate the previous secret inside the post-rotation grace window,
		// mirroring console-token verification.
		if err != nil && prev != "" && now.Before(prevUntil) {
			err = verifyCommandAuth(prev, host, r, now)
		}
		if err == nil {
			err = checkSignedRequest(w, r, now)
		}
		if err != nil {
			log.Printf("command-auth: rejected %s %s from %s: %v", r.Method, r.URL.Path, r.RemoteAddr, err)
			http.Error(w, "command authentication failed", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// requireCommandAuthOrLocal also answers programs on this host: the update
// script asks whether a migration is running.
func requireCommandAuthOrLocal(next http.HandlerFunc) http.HandlerFunc {
	signed := requireCommandAuth(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil && peer.Addr().Unmap().IsLoopback() {
			next(w, r)
			return
		}
		signed(w, r)
	}
}
