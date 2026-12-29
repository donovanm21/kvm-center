package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

func migrationCSRFor(t *testing.T, names ...string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: names}, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
}

func TestMigrationCertificateIsGivenToCertifiedHosts(t *testing.T) {
	h := newIdentityHarness(t)
	var err error
	if h.s.migrationCA, err = ensureMigrationCA(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	one, two := h.enrol("hv01.example"), h.enrol("hv02.example")
	h.post(two, report("hv02.example"))

	p := report("hv01.example")
	p.MigrationCSR = migrationCSRFor(t, "hv01.example", "hv01.storage.example")
	_, reply := h.post(one, p)
	block, _ := pem.Decode([]byte(reply["migration_cert"].(string)))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth} {
		for _, name := range []string{"hv01.example", "hv01.storage.example", "127.0.0.1"} {
			if _, err := cert.Verify(x509.VerifyOptions{Roots: h.s.migrationCA.Pool(), DNSName: name, KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	// QEMU can read the key. It must be worth nothing to libvirt or this server.
	if _, err := cert.Verify(x509.VerifyOptions{Roots: h.ca.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err == nil {
		t.Error("the cluster CA vouches for a certificate that QEMU can read")
	}

	for _, name := range []string{"hv02.example", "HV02.example"} {
		p.MigrationCSR = migrationCSRFor(t, name)
		if _, reply := h.post(one, p); reply["migration_cert"] != nil {
			t.Errorf("hv01 got a certificate for %s", name)
		}
	}

	p.MigrationCSR, p.MigrationCA = "", reply["migration_ca"].(string)
	h.post(one, p)
	if !h.s.streamTLSReady("hv01.example") || h.s.streamTLSReady("hv02.example") {
		t.Error("ready:", h.s.streamTLSReady("hv01.example"), h.s.streamTLSReady("hv02.example"))
	}
	// After a restart of the server, a known host may report without its
	// certificate. Such a report must not turn encryption off.
	h.s.telemetryIdentity = nil
	bare := report("hv01.example")
	bare.MigrationCSR = migrationCSRFor(t, "hv01.example")
	if st, reply := h.post(nil, bare); st != http.StatusOK || reply["migration_ca"] != nil || reply["migration_cert"] != nil {
		t.Errorf("without a certificate: %d %v", st, reply)
	}
	if !h.s.streamTLSReady("hv01.example") {
		t.Error("a report without a certificate turned encryption off")
	}
	// An older agent, installed later, cannot do it.
	if h.post(one, report("hv01.example")); h.s.streamTLSReady("hv01.example") {
		t.Error("an agent that has no certificate counts as ready")
	}
}

func TestMigrationsAreEncryptedWhenBothHostsCan(t *testing.T) {
	for _, way := range []string{"request", "drain"} {
		for _, ready := range []string{"both", "source", "target", "another CA"} {
			t.Run(way+" "+ready, func(t *testing.T) {
				s, u, _ := affinityStore(t)
				var err error
				if s.migrationCA, err = ensureMigrationCA(t.TempDir()); err != nil {
					t.Fatal(err)
				}
				var got string
				agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var c models.CommandRequest
					if json.NewDecoder(r.Body).Decode(&c) == nil && c.Action == "MIGRATE" {
						got = "stream_tls=" + c.Params["stream_tls"]
					}
					_, _ = w.Write([]byte(`{"success":true,"active":false}`))
				}))
				t.Cleanup(agent.Close)
				_, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
				s.hosts["source"].AgentPort, _ = strconv.Atoi(port)
				for _, id := range []string{"source", "target"} {
					switch ready {
					case "both", id:
						s.hosts[id].MigrationCA = s.migrationCA.fingerprint()
					case "another CA":
						s.hosts[id].MigrationCA = "aa:bb"
					}
				}
				want := "stream_tls="
				if ready == "both" {
					want += "yes"
				}
				if way == "drain" {
					drainHost(t.Context(), s, "source", "live", func() bool { return true })
				} else {
					req := affinityRequest(s.hosts["target"].IP)
					req.Params["stream_tls"] = map[bool]string{true: "no", false: "yes"}[ready == "both"]
					req.RequestID = "again"
					if w := migrationRequest(s, u, req); w.Code != http.StatusOK {
						t.Fatal(w.Code, w.Body)
					}
					// A client that lost the answer asks again, and does not know the parameter.
					delete(req.Params, "stream_tls")
					if e := s.commandLog.snapshot()[req.RequestID]; e == nil || !sameCommand(e, "MIGRATE", u.ID, req, req.Params) {
						t.Errorf("a repeated request counts as another command than %+v", e)
					}
				}
				if got != want {
					t.Errorf("the agent got %q, want %q", got, want)
				}
			})
		}
	}
}

func TestHostsWithoutStreamCertificateAreShown(t *testing.T) {
	h := newIdentityHarness(t)
	var err error
	if h.s.migrationCA, err = ensureMigrationCA(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	problems := func() string {
		var out []string
		for _, p := range h.s.streamTLSProblems() {
			out = append(out, p.Resource+" "+p.Summary)
		}
		return strings.Join(out, "\n")
	}
	one := h.enrol("hv01.example")
	h.post(one, report("hv01.example"))
	if got := problems(); got != "" {
		t.Error("a single host has nowhere to migrate to:", got)
	}

	two := h.enrol("hv02.example")
	p := report("hv02.example")
	p.MigrationCA = h.s.migrationCA.fingerprint()
	h.post(two, p)
	if got := problems(); !strings.Contains(got, "host/hv01.example ") || !strings.Contains(got, "upgrade it") || strings.Contains(got, "hv02") {
		t.Error("old agent:", got)
	}
	p = report("hv01.example")
	p.MigrationTLSNote = "/etc/pki/qemu holds others"
	if h.post(one, p); !strings.Contains(problems(), p.MigrationTLSNote) {
		t.Error("reason missing:", problems())
	}
	p.MigrationTLSNote = "off"
	if h.post(one, p); problems() != "" {
		t.Error("switched off on purpose:", problems())
	}
}

func TestMigrationCARepairsItself(t *testing.T) {
	dir := t.TempDir()
	first, err := ensureMigrationCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := ensureMigrationCA(dir); err != nil || again.fingerprint() != first.fingerprint() {
		t.Fatal("not kept", err)
	}
	other := t.TempDir()
	if _, err := ensureMigrationCA(other); err != nil {
		t.Fatal(err)
	}
	foreign, err := os.ReadFile(filepath.Join(other, "migration-ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]func(key string) error{
		"no key":           os.Remove,
		"empty key":        func(key string) error { return os.WriteFile(key, nil, 0o600) },
		"another CA's key": func(key string) error { return os.WriteFile(key, foreign, 0o600) },
	} {
		before, err := ensureMigrationCA(dir)
		if err != nil {
			t.Fatal(name, err)
		}
		if err := damage(filepath.Join(dir, "migration-ca.key")); err != nil {
			t.Fatal(err)
		}
		after, err := ensureMigrationCA(dir)
		if err != nil || after.fingerprint() == before.fingerprint() {
			t.Error(name, "not replaced:", err)
		}
	}
	if st, err := os.Stat(filepath.Join(dir, "migration-ca.key")); err != nil || st.Mode().Perm() != 0o600 {
		t.Error(st.Mode(), err)
	}
}
