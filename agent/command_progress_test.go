package main

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// The server has a self-signed certificate by default and takes progress only
// from a host that presents its own.
func TestReportCommandProgressPresentsCertificate(t *testing.T) {
	ca := newTelemetryTestCA(t, "cluster CA")
	certified := make(chan bool, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		certified <- r.URL.Path == "/api/agent/command-progress" && len(r.TLS.VerifiedChains) > 0
	}))
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	srv.TLS = &tls.Config{ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven}
	srv.StartTLS()
	defer srv.Close()

	oldURL, oldClient := telemetryServerURL, telemetryClient
	defer func() { telemetryServerURL, telemetryClient = oldURL, oldClient }()
	cert := ca.leaf(t, time.Now().Add(time.Hour))
	telemetryServerURL = srv.URL
	telemetryClient = newTelemetryClient(func() (tls.Certificate, bool) { return cert, true })

	ReportCommandProgress(models.CommandRequest{RequestID: "req_p", Action: "DELETE_SNAPSHOT"}, 42, "commit", "")
	select {
	case ok := <-certified:
		if !ok {
			t.Fatal("progress arrived without the enrolment certificate")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("progress never reached the server")
	}
}
