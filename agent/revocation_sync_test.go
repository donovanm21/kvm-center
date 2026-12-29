package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type listCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newListCA(t *testing.T) listCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kvm-center cluster CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return listCA{cert, key}
}

func (c listCA) list(t *testing.T, number int64) string {
	t.Helper()
	der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{Number: big.NewInt(number), ThisUpdate: time.Now(), NextUpdate: time.Now().Add(time.Hour),
		RevokedCertificateEntries: []x509.RevocationListEntry{{SerialNumber: big.NewInt(number), RevocationTime: time.Now()}}}, c.cert, c.key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}))
}

func TestRevocationListIsInstalled(t *testing.T) {
	dir := t.TempDir()
	oldCA, oldCRL, oldLoad := libvirtCACertPath, libvirtCRLPath, loadLibvirtTLS
	t.Cleanup(func() { libvirtCACertPath, libvirtCRLPath, loadLibvirtTLS = oldCA, oldCRL, oldLoad })
	libvirtCACertPath, libvirtCRLPath = filepath.Join(dir, "cacert.pem"), filepath.Join(dir, "cacrl.pem")
	loads, changes := 0, 0
	var loadErr error
	loadLibvirtTLS = func() error { loads++; return loadErr }

	status, body := http.StatusOK, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	newSync := func() *revocationSync {
		return &revocationSync{client: server.Client(), url: server.URL, changed: func() { changes++ }}
	}
	r := newSync()
	step := func(name string, wantErr bool, installed string, wantLoads, wantChanges int) {
		t.Helper()
		err := r.pull()
		got, _ := os.ReadFile(libvirtCRLPath)
		if (err != nil) != wantErr || string(got) != installed || loads != wantLoads || changes != wantChanges {
			t.Errorf("%s: error %v, right list %v, %d loads (want %d), %d changes (want %d)", name, err, string(got) == installed, loads, wantLoads, changes, wantChanges)
		}
	}

	ca, stranger := newListCA(t), newListCA(t)
	first, second := ca.list(t, 5), ca.list(t, 6)
	body = first
	step("not enrolled", false, "", 0, 0)
	if err := os.WriteFile(libvirtCACertPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	status, body = http.StatusNotFound, "older server"
	step("older server", false, "", 0, 0)
	status, body = http.StatusOK, stranger.list(t, 9)
	step("signed by somebody else", true, "", 0, 0)
	body = "<html>"
	step("not a list", true, "", 0, 0)

	body = first
	step("first list", false, first, 1, 1)
	step("the same again", false, first, 1, 1)
	body = second
	loadErr = errors.New("libvirtd is busy")
	step("libvirt does not take it", true, second, 2, 2)
	loadErr = nil
	step("it is tried again", false, second, 3, 2)
	body = first
	step("an older list", true, second, 3, 2)

	r, body = newSync(), second
	step("after a restart of the agent", false, second, 4, 2)
	if err := os.WriteFile(libvirtCRLPath, []byte(stranger.list(t, 99)), 0o644); err != nil {
		t.Fatal(err)
	}
	r = newSync()
	step("a leftover of another CA", false, second, 5, 3)
}
