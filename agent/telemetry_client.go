package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"log"
	"net/http"
	"strings"
	"syscall"
	"time"
)

// telemetryClient posts telemetry with this host's enrolment certificate as
// the TLS client certificate, which is how the server knows the report is
// really from this host. Separate from httpClient so a bad certificate can't
// break self-update downloads. Nil when the server URL is plain HTTP.
var telemetryClient *http.Client

func newTelemetryClient(load func() (tls.Certificate, bool)) *http.Client {
	cfg := agentServerTLSConfig()
	// Loaded per handshake, and every report makes a new connection, so a
	// certificate installed while the agent runs is used on the next report.
	cfg.GetClientCertificate = func(req *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		cert, ok := load()
		// The path is libvirt's standard one, so the certificate may come
		// from another CA. The server aborts the handshake on one it can't
		// verify, so only send a certificate it can accept.
		if !ok || req.SupportsCertificate(&cert) != nil {
			return &tls.Certificate{}, nil
		}
		if cert.Leaf != nil && time.Now().After(cert.Leaf.NotAfter) {
			log.Printf("telemetry: enrolment certificate expired %s; re-enrol this host", cert.Leaf.NotAfter.Format(time.RFC3339))
			return &tls.Certificate{}, nil
		}
		return &cert, nil
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true},
	}
}

// postTelemetry sends one report. If the server rejects the certificate
// during the handshake (for example after its CA was regenerated), it retries
// without one so the server can explain the refusal or accept the report as
// uncertified.
func postTelemetry(url string, data []byte) (*http.Response, error) {
	if telemetryClient == nil {
		return httpClient.Post(url, "application/json", bytes.NewReader(data))
	}
	resp, err := telemetryClient.Post(url, "application/json", bytes.NewReader(data))
	if err != nil && (strings.Contains(err.Error(), "remote error: tls:") ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)) {
		log.Printf("telemetry: server rejected the enrolment certificate (%v); retrying without it — re-enrol this host if this persists", err)
		return httpClient.Post(url, "application/json", bytes.NewReader(data))
	}
	return resp, err
}
