package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"kvm-center/internal/agentauth"
)

// Server→agent command-channel authentication (C1).
//
// The agent's command HTTP listener (:8081) was historically unauthenticated
// — anyone on the management network could drive destructive VM operations.
// We now sign every server→agent command request with the shared fleet
// "console secret" (delivered to enrolled agents via telemetry; see
// telemetry_identity.go), using the contract in internal/agentauth. The agent
// verifies the signature on every route that only the server calls.
//
// Rollout is lockout-proof: the server starts signing the moment it's
// upgraded and advertises command_auth in telemetry replies; agents enforce
// only once they've seen that signal (so an older server that doesn't sign
// can never lock the fleet out). commandAuthDisabled is an emergency
// escape hatch.

// commandAuthDisabled reports the operator kill-switch. When set, the server
// stops signing agent requests and stops advertising command_auth, so agents
// fall back to accepting unsigned commands. Emergency use only.
func commandAuthDisabled() bool {
	return os.Getenv("KVM_CENTER_DISABLE_AGENT_CMD_AUTH") == "1"
}

// agentAuthTransport signs every outbound request to a hypervisor agent's
// command listener so the agent can prove it came from the control plane.
type agentAuthTransport struct {
	secret func() string
	hostID string
	base   http.RoundTripper
}

// agentTransport connects to agents. Some commands take minutes, so a host that
// is down has to be noticed by its missing connection and not by the timeout.
var agentTransport = func() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return t
}()

func (t *agentAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = agentTransport
	}
	// Clone before mutating — RoundTrippers must not modify the caller's
	// request.
	r := req.Clone(req.Context())
	if !commandAuthDisabled() {
		body := agentauth.Streamed
		if req.URL.Path != agentauth.UploadPath {
			var data []byte
			if req.Body != nil {
				var err error
				data, err = io.ReadAll(req.Body)
				req.Body.Close()
				if err != nil {
					return nil, err
				}
				r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(data)), int64(len(data))
			}
			body = agentauth.BodyDigest(data)
		}
		// Agents before version 2 check only the first signature. A missing secret (Sign errors) means
		// the server hasn't minted one yet; send unsigned and let the agent
		// treat it as a not-ready-to-enforce peer, same as a pre-upgrade
		// server.
		if auth, exp, nonce, err := agentauth.Sign(t.secret(), t.hostID, req.Method, req.URL.Path, time.Now(), 0); err == nil {
			r.Header.Set(agentauth.HeaderAuth, auth)
			r.Header.Set(agentauth.HeaderExp, exp)
			r.Header.Set(agentauth.HeaderNonce, nonce)
			if auth, err := agentauth.SignRequest(t.secret(), t.hostID, req.Method, req.URL.RequestURI(), exp, nonce, body); err == nil {
				r.Header.Set(agentauth.HeaderBody, body)
				r.Header.Set(agentauth.HeaderRequest, auth)
			}
		}
	}
	resp, err := base.RoundTrip(r)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		msg := "The agent on " + t.hostID + " refused the signature of this server. Compare the clocks of the two machines. If the agent secret was replaced, wait for the agent's next report."
		body, _ := json.Marshal(map[string]any{"success": false, "error": msg, "message": msg})
		resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		resp.Header.Set("Content-Type", "application/json")
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	if err == nil {
		resp.Body = &limitedAnswer{ReadCloser: resp.Body, left: maxAgentAnswer}
	}
	return resp, err
}

// maxAgentAnswer has room for an uncompressed 4K screenshot and for a listing
// of tens of thousands of volumes.
const maxAgentAnswer = 32 << 20

// limitedAnswer ends an agent's answer with an error when it is longer than any
// real one: the server keeps answers in memory, and one host, or somebody on
// the way to it, must not be able to use all of it.
type limitedAnswer struct {
	io.ReadCloser
	left int64
}

func (a *limitedAnswer) Read(p []byte) (int, error) {
	if int64(len(p)) > a.left+1 {
		p = p[:a.left+1]
	}
	n, err := a.ReadCloser.Read(p)
	if int64(n) > a.left {
		n, a.left = int(a.left), 0
		return n, fmt.Errorf("the agent's answer is larger than %d MiB", maxAgentAnswer>>20)
	}
	a.left -= int64(n)
	return n, err
}

// storedText shortens what an agent said for the logs, which keep thousands of
// entries in memory and are saved as a whole.
func storedText(s string) string {
	const most = 16 << 10
	if len(s) <= most {
		return s
	}
	return strings.ToValidUTF8(s[:most], "") + "…"
}

// relayedStatus is the status for the browser after an agent answered with
// status. A 401 there means that the user's session has ended.
func relayedStatus(status int) int {
	if status == http.StatusUnauthorized {
		return http.StatusBadGateway
	}
	return status
}

// newAgentClient returns an HTTP client that signs requests to hostID's agent
// command listener. Use it for every server→agent command dial so the agent
// can authenticate the control plane.
func (s *Store) newAgentClient(hostID string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: &agentAuthTransport{secret: s.agentSigningSecret, hostID: hostID},
		// Agents never redirect. Following would sign a request for whatever
		// address somebody on the way to the agent wrote into the answer.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the answer is a redirect, which agents never send; check the network between the server and this host")
		},
	}
}
