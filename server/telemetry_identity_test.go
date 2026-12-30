package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/agentauth"
	"kvm-center/internal/models"
)

type identityHarness struct {
	t   *testing.T
	s   *Store
	ca  *ClusterCA
	url string
}

// newIdentityHarness serves telemetry behind the production auth middleware
// and the production client-certificate policy.
func newIdentityHarness(t *testing.T) *identityHarness {
	t.Helper()
	s := newTestStore(t)
	ca := newTestCA(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/telemetry", handleTelemetry(s))
	mux.HandleFunc("/api/agents/migrator-authorized-keys", handleAgentMigratorAuthorizedKeys(s))
	mux.HandleFunc("/api/agent/command-progress", handleAgentCommandProgress(s))
	srv := httptest.NewUnstartedServer(authMiddleware(s, mux))
	srv.TLS = &tls.Config{ClientCAs: ca.Pool(), ClientAuth: tls.VerifyClientCertIfGiven}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &identityHarness{t, s, ca, srv.URL}
}

func (h *identityHarness) enrol(hostID string) *tls.Certificate {
	h.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		h.t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: hostID}}, key)
	if err != nil {
		h.t.Fatal(err)
	}
	certPEM, serial, fp, nb, na, err := h.ca.SignHypervisorCSR(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), hostID, nil, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.s.recordHypervisorCert(&models.HypervisorCert{HostID: hostID, SerialHex: serial, Fingerprint: fp, NotBefore: nb, NotAfter: na, IssuedAt: time.Now()})
	block, _ := pem.Decode(certPEM)
	return &tls.Certificate{Certificate: [][]byte{block.Bytes}, PrivateKey: key}
}

func (h *identityHarness) post(cert *tls.Certificate, p models.TelemetryPayload) (int, map[string]any) {
	h.t.Helper()
	return h.postTo("/api/telemetry", cert, p)
}

func (h *identityHarness) postTo(path string, cert *tls.Certificate, p any) (int, map[string]any) {
	h.t.Helper()
	cfg := &tls.Config{InsecureSkipVerify: true}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	tr := &http.Transport{TLSClientConfig: cfg}
	defer tr.CloseIdleConnections()
	raw, _ := json.Marshal(p)
	resp, err := (&http.Client{Transport: tr}).Post(h.url+path, "application/json", bytes.NewReader(raw))
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (h *identityHarness) authorizedKeys() string {
	w := httptest.NewRecorder()
	handleAgentMigratorAuthorizedKeys(h.s)(w, httptest.NewRequest("GET", "/api/agents/migrator-authorized-keys", nil))
	return w.Body.String()
}

func report(host string) models.TelemetryPayload {
	return models.TelemetryPayload{HostID: host, AgentPort: 8081, MigratorPubkey: "ssh-ed25519 KEY-" + host, SSHHostKeys: []string{"ssh-ed25519 HOSTKEY-" + host}}
}

func TestTelemetry_CertifiedAgentGetsSecret(t *testing.T) {
	h := newIdentityHarness(t)
	st, out := h.post(h.enrol("hv01"), report("hv01"))
	if st != 200 || out["console_secret"] != h.s.GetOrCreateConsoleSecret() || out["command_auth"] != true {
		t.Fatalf("status=%d reply=%v", st, out)
	}
	if !strings.Contains(h.authorizedKeys(), "KEY-hv01") {
		t.Fatal("certified host's key not published")
	}
	if h.s.telemetryUncertified("hv01") {
		t.Fatal("flagged uncertified")
	}
}

func TestTelemetry_StrangerIsRefused(t *testing.T) {
	h := newIdentityHarness(t)
	st, out := h.post(nil, report("stranger"))
	if st != http.StatusForbidden || out["console_secret"] != nil {
		t.Fatalf("status=%d reply=%v", st, out)
	}
	if h.s.GetHost("stranger") != nil || h.authorizedKeys() != "" {
		t.Fatal("refused report changed state")
	}
}

// An agent that predates client certificates keeps reporting inventory after
// a server upgrade, but nothing that carries trust.
func TestTelemetry_ExistingHostWithoutCertificate(t *testing.T) {
	h := newIdentityHarness(t)
	seed := report("hv01")
	seed.IP = "127.0.0.1"
	if err := h.s.ApplyTelemetry(&seed); err != nil {
		t.Fatal(err)
	}

	p := report("hv01")
	p.MigratorPubkey, p.SSHHostKeys = "ssh-ed25519 EVIL", []string{"ssh-ed25519 EVIL"}
	p.CPUUsage = 42
	st, out := h.post(nil, p)
	if st != 200 || h.s.GetHost("hv01").CPUUsage != 42 {
		t.Fatalf("inventory not applied: status=%d reply=%v", st, out)
	}
	if _, leaked := out["console_secret"]; leaked {
		t.Fatal("secret returned without a certificate")
	}
	// Agents read a missing command_auth as "accept unsigned commands".
	if out["command_auth"] != true {
		t.Fatal("reply would switch off command authentication on the agent")
	}
	if got := h.s.GetHost("hv01"); got.MigratorPubkey != seed.MigratorPubkey || got.SSHHostKeys[0] != seed.SSHHostKeys[0] {
		t.Fatalf("keys replaced: %+v", got)
	}
	if !h.s.telemetryUncertified("hv01") {
		t.Fatal("not flagged uncertified")
	}

	p.AgentPort = 9999
	if st, _ := h.post(nil, p); st != http.StatusForbidden {
		t.Fatalf("port takeover: status=%d", st)
	}
	elsewhere := report("hv02")
	elsewhere.IP = "192.0.2.10"
	if err := h.s.ApplyTelemetry(&elsewhere); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.post(nil, report("hv02")); st != http.StatusForbidden || h.s.GetHostAgentAddr("hv02") != "192.0.2.10:8081" {
		t.Fatalf("address takeover: status=%d addr=%s", st, h.s.GetHostAgentAddr("hv02"))
	}
}

func TestTelemetry_CertifiedHostCannotBeDowngraded(t *testing.T) {
	h := newIdentityHarness(t)
	if st, _ := h.post(h.enrol("hv01"), report("hv01")); st != 200 {
		t.Fatal(st)
	}
	if st, _ := h.post(nil, report("hv01")); st != http.StatusForbidden {
		t.Fatalf("status=%d", st)
	}
}

func TestTelemetry_CertificateMustMatchHostAndRecord(t *testing.T) {
	h := newIdentityHarness(t)
	other := h.enrol("hv02")
	if st, out := h.post(other, report("hv01")); st != http.StatusForbidden || out["console_secret"] != nil {
		t.Fatalf("hv02's certificate reported as hv01: status=%d", st)
	}
	old := h.enrol("hv01")
	current := h.enrol("hv01") // re-enrolment supersedes the first certificate
	if st, _ := h.post(old, report("hv01")); st != http.StatusForbidden {
		t.Fatalf("superseded certificate: status=%d", st)
	}
	if st, _ := h.post(current, report("hv01")); st != 200 {
		t.Fatalf("current certificate: status=%d", st)
	}
	if err := h.s.revokeHypervisorCert("hv01", "test", "test"); err != nil {
		t.Fatal(err)
	}
	if _, out := h.post(current, report("hv01")); out["console_secret"] != nil {
		t.Fatal("revoked certificate still obtains the secret")
	}
	// Neither the certificate nor leaving it out helps, also after a restart.
	h.s.telemetryIdentity = nil
	for _, cert := range []*tls.Certificate{current, nil} {
		if st, _ := h.post(cert, report("hv01")); st != http.StatusForbidden {
			t.Errorf("a revoked host still reports: status=%d", st)
		}
	}
	if st, _ := h.post(h.enrol("hv01"), report("hv01")); st != 200 {
		t.Errorf("enrolled again: status=%d", st)
	}
}

func TestTelemetry_OverrideNeverReleasesTrust(t *testing.T) {
	t.Setenv("KVM_CENTER_ALLOW_UNENROLLED_AGENTS", "1")
	h := newIdentityHarness(t)
	st, out := h.post(nil, report("lab"))
	if st != 200 || h.s.GetHost("lab") == nil {
		t.Fatalf("status=%d", st)
	}
	if out["console_secret"] != nil || h.authorizedKeys() != "" {
		t.Fatal("override released the secret or accepted a key")
	}
}

func TestSameAgentHost(t *testing.T) {
	if !sameAgentHost("HV01", "hv01") || sameAgentHost("hv01", "hv01.example.test") || sameAgentHost("", "") {
		t.Fatal("without a cluster domain only equal names match")
	}
	t.Setenv("KVM_CENTER_CLUSTER_DOMAIN", "example.test")
	if !sameAgentHost("hv01", "hv01.example.test") || !sameAgentHost("hv01.example.test", "hv01") || sameAgentHost("hv01", "hv01.other.test") {
		t.Fatal("cluster domain matching")
	}
}

func TestAgentSecretRotate(t *testing.T) {
	h := newIdentityHarness(t)
	cert := h.enrol("hv01")
	h.post(cert, report("hv01"))
	legacy := report("hv02")
	legacy.IP = "192.0.2.10"
	if err := h.s.ApplyTelemetry(&legacy); err != nil {
		t.Fatal(err)
	}
	old := h.s.GetOrCreateConsoleSecret()
	rotate := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleAgentSecretRotate(h.s)(w, httptest.NewRequest("POST", "/api/admin/agent-secret/rotate"+q, nil))
		return w
	}
	if w := rotate(""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "hv02") || h.s.GetOrCreateConsoleSecret() != old {
		t.Fatalf("rotation should wait for hv02: %d %s", w.Code, w.Body)
	}
	if w := rotate("?force=1"); w.Code != 200 {
		t.Fatalf("forced rotation: %d %s", w.Code, w.Body)
	}
	_, out := h.post(cert, report("hv01"))
	next, _ := out["console_secret"].(string)
	if next == "" || next == old {
		t.Fatal("certified agent didn't receive the new secret")
	}
	if out["console_secret_prev"] != old {
		t.Fatal("an agent that starts now would refuse what is signed with the outgoing secret")
	}
	if _, out := h.post(nil, report("hv02")); out["console_secret_prev"] != nil {
		t.Fatal("outgoing secret sent without a certificate")
	}

	// Until agents have had time to pick it up, sign with the old one.
	if h.s.agentSigningSecret() != old {
		t.Fatal("overlap should sign with the outgoing secret")
	}
	h.s.mu.Lock()
	h.s.consoleSecretRotated = time.Now().Add(-consoleSecretSignOverlap)
	h.s.mu.Unlock()
	now := time.Now()
	a, e, n, err := agentauth.Sign(h.s.agentSigningSecret(), "hv01", "POST", "/command", now, 0)
	if err != nil || agentauth.Verify(next, "hv01", "POST", "/command", a, e, n, now) != nil {
		t.Fatal("should sign with the new secret after the overlap")
	}
	if agentauth.Verify(old, "hv01", "POST", "/command", a, e, n, now) == nil {
		t.Fatal("old secret still valid after the overlap")
	}
	if _, out := h.post(cert, report("hv01")); out["console_secret"] != next || out["console_secret_prev"] != nil {
		t.Fatal("the outgoing secret is sent after the overlap")
	}

	h.s.saveWG.Wait()
	if reloaded := NewStore(h.s.dataFile); reloaded.GetOrCreateConsoleSecret() != next {
		t.Fatal("rotation not persisted")
	}
}

// The documentation describes this: an expired certificate makes the host one
// without a certificate, not an unknown one.
func TestTelemetry_ExpiredCertificate(t *testing.T) {
	h := newIdentityHarness(t)
	if st, _ := h.post(h.enrol("hv01"), report("hv01")); st != 200 {
		t.Fatal(st)
	}
	h.s.mu.Lock()
	h.s.hypervisorCerts["hv01"].NotAfter = time.Now().Add(-time.Hour)
	h.s.mu.Unlock()
	st, out := h.post(nil, report("hv01")) // agents don't send an expired one
	if st != 200 || out["console_secret"] != nil || !h.s.telemetryUncertified("hv01") || h.s.HostMTLSReady("hv01") {
		t.Fatalf("status=%d reply=%v", st, out)
	}
}
