// Package agentauth defines the shared HMAC contract that authenticates
// the control-plane server's command requests to a hypervisor agent's
// command HTTP listener (the historically unauthenticated :8081 channel).
//
// Both sides import this package so the canonical signing string, header
// names, and TTL can never drift between the server (signer) and the agent
// (verifier). The HMAC key is the same fleet "console secret" the server
// already gossips to every agent in its telemetry reply (see
// console_auth.go on the agent and console_token.go on the server), so no
// new secret distribution is required.
//
// A signed request carries three headers:
//
//	X-Kvmc-Cmd-Auth:  base64url(HMAC-SHA256(secret, "hostID|METHOD|PATH|exp|nonce"))
//	X-Kvmc-Cmd-Exp:   unix expiry (seconds)
//	X-Kvmc-Cmd-Nonce: random base64url nonce
//
// That first signature does not cover the query and the body, and it can be
// replayed within its TTL. Version 2 adds two headers that close this; a server
// sends both signatures, and an agent insists on the second one as soon as the
// server has said that it sends it ("command_auth_version" in telemetry replies):
//
//	X-Kvmc-Cmd-Body:         hex SHA-256 of the body, or "streamed" for an upload
//	X-Kvmc-Cmd-Request-Auth: HMAC over host, method, path with query, expiry, nonce and body
//
// The agent accepts each nonce of a changing request once.
package agentauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Version is the newest signature that this code sends and checks.
const Version = 2

// UploadPath is the only request whose body is not covered: a disk image is
// passed on while it arrives, so its digest is not known at the start.
const UploadPath = "/storage-upload"

// Streamed stands in for the digest of such a body.
const Streamed = "streamed"

// Header names carried on an authenticated command request.
const (
	HeaderAuth  = "X-Kvmc-Cmd-Auth"
	HeaderExp   = "X-Kvmc-Cmd-Exp"
	HeaderNonce = "X-Kvmc-Cmd-Nonce"

	HeaderBody    = "X-Kvmc-Cmd-Body"
	HeaderRequest = "X-Kvmc-Cmd-Request-Auth"
)

// DefaultTTL is how long a signed request stays valid. Short because the
// server signs every request fresh; generous enough to absorb clock skew
// and transit.
const DefaultTTL = 60 * time.Second

// ErrNoSecret is returned when signing or verifying without a key.
var ErrNoSecret = errors.New("agentauth: no secret")

// mac computes the canonical HMAC for the given request fields.
func mac(secret, hostID, method, path string, exp int64, nonce string) string {
	h := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(h, "%s|%s|%s|%d|%s", hostID, strings.ToUpper(method), path, exp, nonce)
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// BodyDigest is the value of HeaderBody for a body that is known in full.
func BodyDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// SignRequest returns the value of HeaderRequest. uri is the path with the
// query, body the value of HeaderBody; exp and nonce are those of Sign.
func SignRequest(secret, hostID, method, uri, exp, nonce, body string) (string, error) {
	if secret == "" {
		return "", ErrNoSecret
	}
	h := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(h, "kvmc request v2\n%s\n%s\n%s\n%s\n%s\n%s", hostID, strings.ToUpper(method), uri, exp, nonce, body)
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)), nil
}

// VerifyRequest returns nil iff auth is a valid, unexpired signature of the
// request. The caller compares the received body with the signed digest.
func VerifyRequest(secret, hostID, method, uri, auth, exp, nonce, body string, now time.Time) error {
	if auth == "" || nonce == "" || body == "" {
		return errors.New("agentauth: missing auth headers")
	}
	expUnix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil {
		return fmt.Errorf("agentauth: bad exp: %w", err)
	}
	if now.Unix() > expUnix {
		return errors.New("agentauth: expired")
	}
	want, err := SignRequest(secret, hostID, method, uri, exp, nonce, body)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(want), []byte(auth)) != 1 {
		return errors.New("agentauth: signature mismatch")
	}
	return nil
}

// Sign produces the header values for a command request to hostID's agent.
// path is the request URL path (no query string). now is normally
// time.Now(); ttl of 0 uses DefaultTTL.
func Sign(secret, hostID, method, path string, now time.Time, ttl time.Duration) (auth, exp, nonce string, err error) {
	if secret == "" {
		return "", "", "", ErrNoSecret
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	var b [16]byte
	if _, err = rand.Read(b[:]); err != nil {
		return "", "", "", fmt.Errorf("agentauth: nonce: %w", err)
	}
	nonce = base64.RawURLEncoding.EncodeToString(b[:])
	expUnix := now.Add(ttl).Unix()
	exp = strconv.FormatInt(expUnix, 10)
	auth = mac(secret, hostID, method, path, expUnix, nonce)
	return auth, exp, nonce, nil
}

// Verify returns nil iff the supplied header values are a valid, unexpired
// signature for this host+method+path under secret. The comparison is
// constant-time. method and path must match what the signer used (the
// agent passes its own host ID and the inbound request's method/path).
func Verify(secret, hostID, method, path, auth, exp, nonce string, now time.Time) error {
	if secret == "" {
		return ErrNoSecret
	}
	if auth == "" || exp == "" || nonce == "" {
		return errors.New("agentauth: missing auth headers")
	}
	expUnix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil {
		return fmt.Errorf("agentauth: bad exp: %w", err)
	}
	if now.Unix() > expUnix {
		return errors.New("agentauth: expired")
	}
	want := mac(secret, hostID, method, path, expUnix, nonce)
	if subtle.ConstantTimeCompare([]byte(want), []byte(auth)) != 1 {
		return errors.New("agentauth: signature mismatch")
	}
	return nil
}
