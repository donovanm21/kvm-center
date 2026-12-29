package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/agentauth"
)

// What arrives at the agent must be what the signature describes.
func TestAgentRequestsAreSignedWhole(t *testing.T) {
	const secret, host = "s", "hv 1"
	var got string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = string(body)
		digest := r.Header.Get(agentauth.HeaderBody)
		if want := agentauth.BodyDigest(body); digest != want && (r.URL.Path != agentauth.UploadPath || digest != agentauth.Streamed) {
			t.Errorf("%s: digest %q", r.URL, digest)
		}
		if r.URL.Path == agentauth.UploadPath && digest != agentauth.Streamed {
			t.Error("an upload was read before it was sent")
		}
		for _, err := range []error{
			agentauth.Verify(secret, host, r.Method, r.URL.Path, r.Header.Get(agentauth.HeaderAuth), r.Header.Get(agentauth.HeaderExp), r.Header.Get(agentauth.HeaderNonce), time.Now()),
			agentauth.VerifyRequest(secret, host, r.Method, r.URL.RequestURI(), r.Header.Get(agentauth.HeaderRequest), r.Header.Get(agentauth.HeaderExp), r.Header.Get(agentauth.HeaderNonce), digest, time.Now()),
		} {
			if err != nil {
				t.Errorf("%s %s: %v", r.Method, r.URL, err)
			}
		}
	}))
	defer agent.Close()
	client := &http.Client{Transport: &agentAuthTransport{secret: func() string { return secret }, hostID: host}}
	for _, c := range []struct {
		method, uri string
		body        io.Reader
		want        string
	}{
		{"GET", "/screenshot/web%20%26%20db%2F1", nil, ""},
		{"GET", "/command-outcome?request_id=a%26b", nil, ""},
		{"POST", "/command", strings.NewReader(`{"action":"START"}`), `{"action":"START"}`},
		{"POST", "/vm-create", io.MultiReader(strings.NewReader("of unknown "), strings.NewReader("length")), "of unknown length"},
		{"POST", agentauth.UploadPath + "?path=%2Fimages%2Fa+b", io.MultiReader(strings.NewReader("disk")), "disk"},
	} {
		req, err := http.NewRequest(c.method, agent.URL+c.uri, c.body)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got != c.want {
			t.Errorf("%s: body %q", c.uri, got)
		}
	}
}
