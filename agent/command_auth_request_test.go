package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/agentauth"
)

const requestSecret = "shared-fleet-secret"

func enforceVersion2(t *testing.T) {
	t.Helper()
	resetCmdAuthState()
	t.Cleanup(resetCmdAuthState)
	SetConsoleSecret(requestSecret)
	commandAuthVersion.Store(2)
}

// requestSignedFor signs target and body as the server does.
func requestSignedFor(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	digest := agentauth.BodyDigest([]byte(body))
	if r.URL.Path == agentauth.UploadPath {
		digest = agentauth.Streamed
	}
	auth, exp, nonce, err := agentauth.Sign(requestSecret, "test-host", method, r.URL.Path, time.Now(), 0)
	if err != nil {
		t.Fatal(err)
	}
	full, err := agentauth.SignRequest(requestSecret, "test-host", method, r.URL.RequestURI(), exp, nonce, digest)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{agentauth.HeaderAuth: auth, agentauth.HeaderExp: exp, agentauth.HeaderNonce: nonce, agentauth.HeaderBody: digest, agentauth.HeaderRequest: full} {
		r.Header.Set(name, value)
	}
	return r
}

func TestSignedRequestReachesTheHandlerWithItsBody(t *testing.T) {
	enforceVersion2(t)
	var got string
	h := requireCommandAuth(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	})
	for _, r := range []*http.Request{
		requestSignedFor(t, "POST", "/command", `{"action":"START"}`),
		requestSignedFor(t, "POST", agentauth.UploadPath+"?path=%2Fimages%2Fa%20b", "disk image"),
		requestSignedFor(t, "GET", "/screenshot/web%20%26%20db", ""),
	} {
		want, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(want)))
		if rec := serve(h, r); rec.Code != http.StatusOK || got != string(want) {
			t.Errorf("%s: %d, body %q", r.URL, rec.Code, got)
		}
	}
}

// Somebody who reads the plain HTTP traffic has every header of a real request.
func TestCapturedSignatureAuthorizesNothingElse(t *testing.T) {
	enforceVersion2(t)
	reached := 0
	h := requireCommandAuth(func(http.ResponseWriter, *http.Request) { reached++ })
	attack := func(name, method, target, body string, original *http.Request, change func(http.Header)) {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header = original.Header.Clone()
		if change != nil {
			change(r.Header)
		}
		if rec := serve(h, r); rec.Code != http.StatusUnauthorized || reached != 0 {
			t.Errorf("%s: %d, handler reached %d times", name, rec.Code, reached)
			reached = 0
		}
	}
	start := requestSignedFor(t, "POST", "/command", `{"action":"START"}`)
	attack("other body", "POST", "/command", `{"action":"DELETE"}`, start, nil)
	attack("only the old signature", "POST", "/command", `{"action":"DELETE"}`, start, func(h http.Header) {
		h.Del(agentauth.HeaderRequest)
		h.Del(agentauth.HeaderBody)
	})
	attack("body declared as streamed", "POST", "/command", `{"action":"DELETE"}`, start, func(h http.Header) { h.Set(agentauth.HeaderBody, agentauth.Streamed) })
	file := requestSignedFor(t, "DELETE", "/storage-file?path=%2Fimages%2Fold.iso", "")
	attack("other file", "DELETE", "/storage-file?path=%2Fimages%2Fdisk.qcow2", "", file, nil)
	upload := requestSignedFor(t, "POST", agentauth.UploadPath+"?path=%2Fimages", "x")
	attack("upload as command", "POST", "/command", `{"action":"DELETE"}`, upload, nil)

	if rec := serve(h, start); rec.Code != http.StatusOK || reached != 1 {
		t.Fatalf("the original request: %d", rec.Code)
	}
	reached = 0
	attack("the same request again", "POST", "/command", `{"action":"START"}`, start, nil)
}

func TestUsedNoncesAreForgottenAfterTheyExpire(t *testing.T) {
	now := time.Now()
	exp := func(at time.Time) string { return strconv.FormatInt(at.Unix(), 10) }
	if !firstUse("a", exp(now.Add(time.Minute)), now) || firstUse("a", exp(now.Add(time.Minute)), now) {
		t.Fatal("a nonce counts once")
	}
	firstUse("b", exp(now.Add(5*time.Minute)), now.Add(2*time.Minute))
	usedNoncesMu.Lock()
	defer usedNoncesMu.Unlock()
	if _, kept := usedNonces["a"]; kept {
		t.Error("expired nonce kept")
	}
	delete(usedNonces, "b")
}

// Every route is listed here with the caller that may use it without a signature.
func TestOnlyTheServerReadsFromTheAgent(t *testing.T) {
	enforceVersion2(t)
	mux := commandMux()
	for _, path := range []string{"/command-outcome?request_id=x", "/screenshot/vm", "/snapshots/vm", "/vm-create-info", "/migrate-status", "/storage-browse?path=/"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil)) // from 192.0.2.1
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d without a signature", path, rec.Code)
		}
	}
	for path, peer := range map[string]string{"/migrate-status": "127.0.0.1:4000", "/health": "192.0.2.1:4000"} {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = peer
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		if rec.Code != http.StatusOK {
			t.Errorf("%s from %s: %d", path, peer, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, requestSignedFor(t, "GET", "/migrate-status", ""))
	if rec.Code != http.StatusOK {
		t.Errorf("signed read: %d", rec.Code)
	}
}

func TestVersionFollowsTheServer(t *testing.T) {
	resetCmdAuthState()
	t.Cleanup(resetCmdAuthState)
	for _, c := range []struct {
		reply string
		want  int32
	}{
		{`{"command_auth":true}`, 1},                           // server before version 2
		{`{"command_auth":true,"command_auth_version":2}`, 2},  //
		{`{"command_auth":true,"command_auth_version":9}`, 2},  // newer server
		{`{"command_auth":false,"command_auth_version":2}`, 0}, // switched off
		{`{"command_auth":true,"command_auth_version":-1}`, 1}, //
	} {
		ParseTelemetryReply([]byte(c.reply))
		if got := commandAuthVersion.Load(); got != c.want {
			t.Errorf("%s: %d, want %d", c.reply, got, c.want)
		}
	}
}
