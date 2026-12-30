package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// migrationCAForTest answers requests like the server.
type migrationCAForTest struct {
	cert *x509.Certificate
	pem  string
	key  *ecdsa.PrivateKey
}

func newMigrationCAForTest(t *testing.T, name string) *migrationCAForTest {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(1000 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &migrationCAForTest{cert, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), key}
}

func (c *migrationCAForTest) answer(t *testing.T, csrPEM string, valid time.Duration) string {
	t.Helper()
	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil {
		t.Fatal("no request")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(valid), DNSNames: csr.DNSNames, IPAddresses: csr.IPAddresses, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}, c.cert, csr.PublicKey, c.key)
	if err != nil {
		t.Fatal(err)
	}
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	reply, _ := json.Marshal(map[string]any{"migration_ca": certFingerprint(c.cert), "migration_cert": cert, "migration_ca_cert": c.pem})
	return string(reply)
}

func migrationTLSHost(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	oldPKI, oldMigrate, oldConf, oldOwner, oldNames, oldAt := qemuPKIDir, qemuMigratePKI, qemuConfPath, qemuOwner, migrationNames, migrationNamesAt
	qemuPKIDir, qemuMigratePKI, qemuConfPath = filepath.Join(dir, "qemu"), filepath.Join(dir, "libvirt-migrate"), filepath.Join(dir, "qemu.conf")
	qemuOwner = func() (int, int, error) { return os.Getuid(), os.Getgid(), nil }
	migrationNames, migrationNamesAt, migrationKey, migrationCSR = []string{"hv01.example", "192.0.2.7"}, time.Now(), nil, ""
	t.Cleanup(func() {
		qemuPKIDir, qemuMigratePKI, qemuConfPath, qemuOwner, migrationNames, migrationNamesAt = oldPKI, oldMigrate, oldConf, oldOwner, oldNames, oldAt
		migrationKey, migrationCSR = nil, ""
	})
}

func migrationReport() (p models.TelemetryPayload) { addMigrationTLS(&p); return }

func TestAgentGetsMigrationCertificates(t *testing.T) {
	migrationTLSHost(t)
	ca := newMigrationCAForTest(t, migrationCAName)
	announce := func(c *migrationCAForTest) { migrationTLSReply(certFingerprint(c.cert), "", "") }
	answer := func(c *migrationCAForTest, csr string, valid time.Duration) {
		var r struct {
			A string `json:"migration_ca"`
			B string `json:"migration_cert"`
			C string `json:"migration_ca_cert"`
		}
		_ = json.Unmarshal([]byte(c.answer(t, csr, valid)), &r)
		migrationTLSReply(r.A, r.B, r.C)
	}

	if p := migrationReport(); p.MigrationCA != "" || p.MigrationCSR != "" {
		t.Fatal("asks before the server has said that it can")
	}
	migrationTLSReply("", "", "") // an older server
	if p := migrationReport(); p.MigrationCSR != "" {
		t.Fatal("asks an older server")
	}
	announce(ca)
	asked := migrationReport()
	announce(ca) // the answer was lost: the same request again
	if p := migrationReport(); p.MigrationCSR == "" || p.MigrationCSR != asked.MigrationCSR {
		t.Fatal("request not repeated")
	}
	answer(ca, asked.MigrationCSR, 90*24*time.Hour)
	if p := migrationReport(); p.MigrationCA != certFingerprint(ca.cert) || p.MigrationCSR != "" {
		t.Fatalf("not installed: %+v", p)
	}
	for name, mode := range map[string]os.FileMode{"ca-cert.pem": 0o644, "server-cert.pem": 0o644, "client-cert.pem": 0o644, "server-key.pem": 0o400, "client-key.pem": 0o400} {
		if st, err := os.Stat(filepath.Join(qemuPKIDir, name)); err != nil || st.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", name, st, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(qemuPKIDir, ".*")); len(left) != 0 {
		t.Error("left behind:", left)
	}
	// Two ends that use the files as QEMU does.
	pair, err := tls.LoadX509KeyPair(filepath.Join(qemuPKIDir, "server-cert.pem"), filepath.Join(qemuPKIDir, "server-key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	a, b := net.Pipe()
	go tls.Server(a, &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}).Handshake()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := tls.Client(b, &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: pool, ServerName: "192.0.2.7"}).HandshakeContext(ctx); err != nil {
		t.Error(err)
	}

	announce(ca)
	if migrationReport().MigrationCSR != "" {
		t.Error("asks although nothing changed")
	}
	migrationNames = []string{"renamed.example"}
	announce(ca)
	if p := migrationReport(); p.MigrationCSR == "" || p.MigrationCA == "" {
		t.Error("a new name of the host needs a new certificate")
	}
	answer(ca, migrationReport().MigrationCSR, 20*24*time.Hour)
	if p := migrationReport(); p.MigrationCSR == "" || p.MigrationCA == "" {
		t.Error("a certificate that ends soon is not renewed, or not used any more")
	}

	// The server has a new CA. A wrong answer changes nothing.
	next := newMigrationCAForTest(t, migrationCAName)
	csr := migrationReport().MigrationCSR
	forged := next.answer(t, csr, time.Hour)
	var r map[string]string
	_ = json.Unmarshal([]byte(forged), &r)
	migrationTLSReply(certFingerprint(ca.cert), r["migration_cert"], r["migration_ca_cert"])
	if p := migrationReport(); p.MigrationCA != certFingerprint(ca.cert) {
		t.Error("installed a CA that is not the announced one")
	}
	announce(next)
	answer(next, migrationReport().MigrationCSR, 90*24*time.Hour)
	if p := migrationReport(); p.MigrationCA != certFingerprint(next.cert) || p.MigrationCSR != "" {
		t.Errorf("new CA not taken over: %+v", p)
	}
	if err := os.Remove(filepath.Join(qemuPKIDir, "client-key.pem")); err != nil {
		t.Fatal(err)
	}
	if migrationReport().MigrationCA != "" {
		t.Error("counts as installed without its key")
	}
}

func TestAgentLeavesOtherQEMUCertificatesAlone(t *testing.T) {
	ca := newMigrationCAForTest(t, migrationCAName)
	for name, set := range map[string]func(t *testing.T) error{
		"own CA": func(t *testing.T) error {
			return errors.Join(os.MkdirAll(qemuPKIDir, 0o755), os.WriteFile(filepath.Join(qemuPKIDir, "ca-cert.pem"), []byte(newMigrationCAForTest(t, "Example CA").pem), 0o644))
		},
		"unreadable": func(t *testing.T) error {
			return errors.Join(os.MkdirAll(qemuPKIDir, 0o755), os.WriteFile(filepath.Join(qemuPKIDir, "server-cert.pem"), []byte("x"), 0o644))
		},
		"folder for migrations": func(t *testing.T) error { return os.MkdirAll(qemuMigratePKI, 0o755) },
		"qemu.conf": func(t *testing.T) error {
			return os.WriteFile(qemuConfPath, []byte("#x\n default_tls_x509_cert_dir = \"/srv/pki\"\n"), 0o644)
		},
		"turned off": func(t *testing.T) error { t.Setenv("KVM_CENTER_MIGRATION_TLS", "0"); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			migrationTLSHost(t)
			if err := set(t); err != nil {
				t.Fatal(err)
			}
			before, _ := filepath.Glob(filepath.Join(qemuPKIDir, "*"))
			migrationTLSReply(certFingerprint(ca.cert), "", "")
			if p := migrationReport(); p.MigrationCSR != "" || p.MigrationCA != "" {
				t.Errorf("%+v", p)
			}
			if after, _ := filepath.Glob(filepath.Join(qemuPKIDir, "*")); !slices.Equal(before, after) {
				t.Error("changed", after)
			}
		})
	}
	t.Run("examples in qemu.conf", func(t *testing.T) {
		migrationTLSHost(t)
		if err := os.WriteFile(qemuConfPath, []byte("#default_tls_x509_cert_dir = \"/etc/pki/qemu\"\n#user = \"root\"\nmigration_host = \"192.0.2.9\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		migrationNames = nil
		migrationTLSReply(certFingerprint(ca.cert), "", "")
		if migrationReport().MigrationCSR == "" || !slices.Contains(migrationNames, "192.0.2.9") {
			t.Error("not asked, or migration_host left out", migrationNames)
		}
	})
}

func TestLiveMigrationUsesTheCertificates(t *testing.T) {
	newFakeHosts(t).addVM("src", "fixture-vm", fakeUUID, "running", "qcow2", "guest data")
	for _, stream := range []string{"yes", "", "no"} {
		var args string
		w := httptest.NewRecorder()
		handleMigrateWithChecks(w, models.CommandRequest{Action: "MIGRATE", Params: map[string]string{"destination": "192.0.2.20", "stream_tls": stream, "copy_storage": "true"}}, "fixture-vm",
			func(context.Context, string) (string, error) { return "running", nil },
			func(string, string) error { return nil },
			func(a []string, _, _, _ string) ([]byte, error) {
				args = " " + strings.Join(a, " ") + " "
				return nil, nil
			})
		if strings.Contains(args, " --tls ") != (stream == "yes") {
			t.Errorf("stream_tls=%q: virsh%s", stream, args)
		}
		if strings.Contains(w.Body.String(), "unencrypted") != (stream != "yes") {
			t.Errorf("stream_tls=%q: %s", stream, w.Body)
		}
	}
}
