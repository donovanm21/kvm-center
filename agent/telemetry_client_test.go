package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTelemetryTestCA(t *testing.T, cn string) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return testCA{cert, key}
}

func (ca testCA) leaf(t *testing.T, notAfter time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "hv01"},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: notAfter,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// The report must always arrive; the certificate only when the server can
// verify it.
func TestPostTelemetry_ClientCertificate(t *testing.T) {
	ca := newTelemetryTestCA(t, "cluster CA")
	valid := time.Now().Add(time.Hour)
	for name, tc := range map[string]struct {
		cert   tls.Certificate
		ok     bool
		wantCN string
	}{
		"enrolled":                    {ca.leaf(t, valid), true, "hv01"},
		"not enrolled":                {tls.Certificate{}, false, ""},
		"expired":                     {ca.leaf(t, time.Now().Add(-time.Hour)), true, ""},
		"unrelated libvirt CA":        {newTelemetryTestCA(t, "other CA").leaf(t, valid), true, ""},
		"regenerated CA of same name": {newTelemetryTestCA(t, "cluster CA").leaf(t, valid), true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got := make(chan string, 2)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cn := ""
				if len(r.TLS.VerifiedChains) > 0 {
					cn = r.TLS.VerifiedChains[0][0].Subject.CommonName
				}
				got <- cn
			}))
			pool := x509.NewCertPool()
			pool.AddCert(ca.cert)
			srv.TLS = &tls.Config{ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven}
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.StartTLS()
			defer srv.Close()

			oldHTTP, oldTelemetry := httpClient, telemetryClient
			defer func() { httpClient, telemetryClient = oldHTTP, oldTelemetry }()
			httpClient = srv.Client()
			telemetryClient = newTelemetryClient(func() (tls.Certificate, bool) { return tc.cert, tc.ok })

			resp, err := postTelemetry(srv.URL, []byte(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if cn := <-got; cn != tc.wantCN {
				t.Fatalf("server saw certificate %q, want %q", cn, tc.wantCN)
			}
		})
	}
}

// A host enrolled (or re-enrolled) while the agent is running must start
// presenting its new certificate without a restart.
func TestPostTelemetry_PicksUpNewCertificate(t *testing.T) {
	ca := newTelemetryTestCA(t, "cluster CA")
	var certified []bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		certified = append(certified, len(r.TLS.VerifiedChains) > 0)
	}))
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	srv.TLS = &tls.Config{ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven}
	srv.StartTLS()
	defer srv.Close()

	cert, enrolled := ca.leaf(t, time.Now().Add(time.Hour)), false
	old := telemetryClient
	defer func() { telemetryClient = old }()
	telemetryClient = newTelemetryClient(func() (tls.Certificate, bool) { return cert, enrolled })
	for range 2 {
		resp, err := postTelemetry(srv.URL, []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		enrolled = true
	}
	if len(certified) != 2 || certified[0] || !certified[1] {
		t.Fatalf("certified per report = %v, want [false true]", certified)
	}
}
