package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// One file with everything is common, and Go accepts it as certificate and as key.
func TestCertificateFileHoldsOnlyCertificates(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	download := func() []byte {
		t.Helper()
		w := httptest.NewRecorder()
		handleTLSCertDownload(certPath)(w, httptest.NewRequest(http.MethodGet, "/api/tls/cert.pem", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	if err := GenerateSelfSigned(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	cert, key := read(certPath), read(keyPath)
	chain := append(bytes.Clone(cert), cert...)
	for name, file := range map[string][]byte{
		"certificate first": bytes.Join([][]byte{cert, key, cert}, nil),
		"key first":         bytes.Join([][]byte{key, chain}, nil),
	} {
		// The administrator put the file there.
		if err := os.WriteFile(certPath, file, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := download(); !bytes.Equal(got, chain) {
			t.Errorf("%s: the download is not the two certificates:\n%s", name, got)
		}
		// The administrator uploads it.
		body, _ := json.Marshal(map[string]string{"cert": string(file), "key": string(file)})
		r := httptest.NewRequest(http.MethodPost, "/api/tls/upload", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handleTLSUpload(certPath, keyPath)(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		if got := read(certPath); !bytes.Equal(got, chain) {
			t.Errorf("%s: stored as certificate:\n%s", name, got)
		}
		if _, err := NewCertReloader(certPath, keyPath).CurrentCert(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
