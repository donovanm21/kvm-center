package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/revokedhost"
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

func (c listCA) list(t *testing.T, number int64, hosts ...string) string {
	t.Helper()
	entries := []x509.RevocationListEntry{{SerialNumber: big.NewInt(number), RevocationTime: time.Now()}}
	for i, host := range hosts {
		name, err := revokedhost.Extension(host)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, x509.RevocationListEntry{SerialNumber: big.NewInt(int64(1000 + i)), RevocationTime: time.Now(), ExtraExtensions: []pkix.Extension{name}})
	}
	der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{Number: big.NewInt(number), ThisUpdate: time.Now(), NextUpdate: time.Now().Add(time.Hour),
		RevokedCertificateEntries: entries}, c.cert, c.key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}))
}

func TestRevocationListIsInstalled(t *testing.T) {
	dir := t.TempDir()
	oldCA, oldCRL, oldLoad, oldClose := libvirtCACertPath, libvirtCRLPath, loadLibvirtTLS, closeLibvirtConnections
	t.Cleanup(func() {
		libvirtCACertPath, libvirtCRLPath, loadLibvirtTLS, closeLibvirtConnections = oldCA, oldCRL, oldLoad, oldClose
	})
	var closed []string
	var closeErr error
	closeLibvirtConnections = func(hosts map[string]bool) error {
		closed = append(closed, strings.Join(slices.Sorted(maps.Keys(hosts)), "+"))
		return closeErr
	}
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

	if closed != nil {
		t.Errorf("connections closed for lists without names: %v", closed)
	}
	third, fourth := ca.list(t, 7, "HV02"), ca.list(t, 8, "HV02", "hv03")
	body, closeErr = third, errors.New("busy")
	step("a host is revoked", true, third, 6, 4)
	closeErr = nil
	step("its connections are tried again", false, third, 7, 4)
	step("nothing new", false, third, 7, 4)
	body = fourth
	step("another host is revoked", false, fourth, 8, 5)
	r = newSync()
	step("the agent restarts", false, fourth, 9, 5)
	if got := strings.Join(closed, " "); got != "hv02 hv02 hv03" {
		t.Errorf("closed connections of %q", got)
	}
}

// Output of libvirt 11.10. A host that is on the list by name loses its open
// connections, others and local ones stay.
func TestConnectionsOfARevokedHostAreClosed(t *testing.T) {
	fakeUnits(t, "virtqemud.socket", "")
	dir := filepath.Dir(libvirtServerCertPath)
	log := filepath.Join(dir, "closed")
	script := `#!/bin/sh
[ "$1 $2 $4" = "-c libvirtd:///system virtproxyd" ] || { echo "error: Failed to connect to the admin server" >&2; exit 1; }
case $3 in
client-list) printf ' Id   Transport   Connected since\n--------------------------------------------\n 4    unix        2026-12-30 14:39:30+0000\n 70   tls         2026-12-30 14:39:30+0000\n 71   tls         2026-12-30 14:39:31+0000\n 72   tls         2026-12-30 14:39:32+0000\n\n' ;;
client-info)
  case $5 in 70) cn=hvtest2.kvmc.test ;; 71) cn=hvtest20.kvmc.test ;; *) echo "error: no such client" >&2; exit 1 ;; esac
  printf 'id             : %s\ntransport      : tls\nsock_addr      : [::ffff:192.0.2.2]:40356\ntls_x509_dname : O=KVM Center hypervisors,CN=%s\n' "$5" "$cn" ;;
client-disconnect) echo "$5" >>"` + log + `" ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "virt-admin"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := closeLibvirtConnections(map[string]bool{"hvtest2.kvmc.test": true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(log); string(got) != "70\n" {
		t.Errorf("closed: %q", got)
	}
}
