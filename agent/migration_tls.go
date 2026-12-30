package main

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"kvm-center/internal/durable"
	"kvm-center/internal/models"
)

// The certificates with which QEMU encrypts the stream of a live migration:
// the memory of the VM, and its disks when they are copied. The agent asks for
// them in its reports and installs them where libvirt looks by default, so
// nothing has to be configured or restarted. See server/migration_tls.go for
// why they do not come from the cluster CA.
//
// All of this runs while a report is sent, one at a time (sendTelemetryMu).

var (
	qemuPKIDir     = "/etc/pki/qemu"
	qemuMigratePKI = "/etc/pki/libvirt-migrate" // libvirt prefers it if it exists
	qemuConfPath   = "/etc/libvirt/qemu.conf"

	migrationKey     *ecdsa.PrivateKey // of the request in migrationCSR
	migrationCSR     string
	migrationNames   []string // under which libvirt announces this host
	migrationNamesAt time.Time
	migrationNote    string // logged last
)

const (
	migrationCAName       = "kvm-center migration CA"
	migrationRenewBefore  = 30 * 24 * time.Hour
	migrationNamesRefresh = time.Hour
)

// addMigrationTLS puts into a report which CA the installed certificates are
// from, and the open request for new ones.
func addMigrationTLS(p *models.TelemetryPayload) {
	if os.Getenv("KVM_CENTER_MIGRATION_TLS") == "0" {
		noteMigrationTLS(errMigrationTLSOff)
		p.MigrationTLSNote = "off"
		return
	}
	if err := migrationTLSUnmanaged(); err != nil {
		noteMigrationTLS(err)
	} else if p.MigrationCA, _, _ = installedMigrationTLS(); p.MigrationCA != "" {
		migrationNote = ""
	}
	p.MigrationCSR, p.MigrationTLSNote = migrationCSR, migrationNote
}

// migrationTLSReply handles the server's answer. Servers that do not know
// about this, or do not trust the report, send no fingerprint.
func migrationTLSReply(fingerprint, cert, caCert string) {
	if fingerprint == "" || migrationTLSUnmanaged() != nil {
		return
	}
	if cert != "" && migrationKey != nil {
		err := installMigrationTLS(fingerprint, []byte(cert), []byte(caCert), migrationKey)
		migrationKey, migrationCSR = nil, ""
		if err != nil {
			noteMigrationTLS(fmt.Errorf("certificate not installed: %w", err))
			return
		}
		log.Printf("migration-tls: certificate installed in %s; live migrations with other hosts that have one are encrypted", qemuPKIDir)
	}
	installed, until, names := installedMigrationTLS()
	if installed == fingerprint && time.Until(until) > migrationRenewBefore && names || migrationCSR != "" {
		return
	}
	if err := requestMigrationTLS(); err != nil {
		noteMigrationTLS(err)
	}
}

var errMigrationTLSOff = errors.New("turned off by KVM_CENTER_MIGRATION_TLS=0")

func noteMigrationTLS(err error) {
	if note := err.Error(); note != migrationNote {
		migrationNote = note
		log.Printf("migration-tls: live migrations of this host are not encrypted: %s", note)
	}
}

var (
	qemuConfTLS  = regexp.MustCompile(`(?m)^\s*(?:default|migrate)_tls_x509_(?:cert_dir|secret_uuid)\s*=`)
	qemuConfUser = regexp.MustCompile(`(?m)^\s*user\s*=\s*"\+?([^"]+)"`)
	qemuConfHost = regexp.MustCompile(`(?m)^\s*migration_host\s*=\s*"([^"]+)"`)
)

// migrationTLSUnmanaged says why the agent leaves this host's certificates for
// QEMU alone: the operator turned this off, or has set up their own.
func migrationTLSUnmanaged() error {
	if os.Getenv("KVM_CENTER_MIGRATION_TLS") == "0" {
		return errMigrationTLSOff
	}
	if conf, _ := os.ReadFile(qemuConfPath); qemuConfTLS.Match(conf) {
		return fmt.Errorf("%s names other certificates for QEMU", qemuConfPath)
	}
	if _, err := os.Stat(qemuMigratePKI); err == nil {
		return fmt.Errorf("%s exists, and libvirt takes the certificates from there", qemuMigratePKI)
	}
	for _, name := range []string{"ca-cert.pem", "server-cert.pem", "client-cert.pem"} {
		data, err := os.ReadFile(filepath.Join(qemuPKIDir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if cert, err := parseCertPEM(data); err != nil || cert.Issuer.CommonName != migrationCAName {
			return fmt.Errorf("%s holds certificates that are not from this server", qemuPKIDir)
		}
	}
	return nil
}

func parseCertPEM(data []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

// installedMigrationTLS returns the fingerprint of the CA whose certificates
// are installed and usable, until when, and whether they name this host as
// libvirt does now. The fingerprint is empty if anything is missing.
func installedMigrationTLS() (fingerprint string, until time.Time, names bool) {
	file := func(name string) string { return filepath.Join(qemuPKIDir, name) }
	caPEM, err := os.ReadFile(file("ca-cert.pem"))
	if err != nil {
		return "", until, false
	}
	ca, err := parseCertPEM(caPEM)
	if err != nil {
		return "", until, false
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	for _, role := range []string{"server", "client"} {
		pair, err := tls.LoadX509KeyPair(file(role+"-cert.pem"), file(role+"-key.pem"))
		if err != nil {
			return "", until, false
		}
		if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
			return "", until, false
		}
		until, names = pair.Leaf.NotAfter, true
		for _, name := range migrationHostNames() {
			names = names && pair.Leaf.VerifyHostname(name) == nil
		}
	}
	return certFingerprint(ca), until, names
}

// certFingerprint writes it as the server does.
func certFingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = hex.EncodeToString([]byte{b})
	}
	return strings.Join(parts, ":")
}

// migrationHostNames are the names the sending QEMU may be told to connect to:
// libvirt on the receiving side picks its own name, or migration_host.
func migrationHostNames() []string {
	if len(migrationNames) > 0 && time.Since(migrationNamesAt) < migrationNamesRefresh {
		return migrationNames
	}
	ctx, cancel := context.WithTimeout(context.Background(), vmTimeout)
	defer cancel()
	out, _ := virshRead(ctx, "hostname")
	names := []string{cmp.Or(strings.TrimSpace(string(out)), hostname())}
	if conf, err := os.ReadFile(qemuConfPath); err == nil {
		if m := qemuConfHost.FindSubmatch(conf); m != nil {
			names = append(names, string(m[1]))
		}
	}
	migrationNames, migrationNamesAt = names, time.Now()
	return names
}

func requestMigrationTLS() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tmpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: hostname()}}
	for _, name := range migrationHostNames() {
		if ip := net.ParseIP(name); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, name)
		}
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		return err
	}
	migrationKey = key
	migrationCSR = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))
	return nil
}

func installMigrationTLS(fingerprint string, certPEM, caPEM []byte, key *ecdsa.PrivateKey) error {
	ca, err := parseCertPEM(caPEM)
	if err != nil {
		return err
	}
	if certFingerprint(ca) != fingerprint {
		return errors.New("the CA certificate is not the announced one")
	}
	cert, err := parseCertPEM(certPEM)
	if err != nil {
		return err
	}
	if err := cert.CheckSignatureFrom(ca); err != nil {
		return err
	}
	if !key.PublicKey.Equal(cert.PublicKey) {
		return errors.New("the certificate belongs to another key")
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	uid, gid, err := qemuOwner()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(qemuPKIDir, 0o755); err != nil {
		return err
	}
	for _, f := range []struct {
		name  string
		data  []byte
		mode  os.FileMode
		owner bool
	}{
		{"server-key.pem", keyPEM, 0o400, true},
		{"client-key.pem", keyPEM, 0o400, true},
		{"server-cert.pem", certPEM, 0o644, false},
		{"client-cert.pem", certPEM, 0o644, false},
		{"ca-cert.pem", caPEM, 0o644, false},
	} {
		if err := replaceFile(filepath.Join(qemuPKIDir, f.name), f.data, f.mode, f.owner, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func replaceFile(path string, data []byte, mode os.FileMode, chown bool, uid, gid int) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".kvm-center-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if chown && err == nil {
		err = tmp.Chown(uid, gid)
	}
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err = durable.Close(tmp, err); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// qemuOwner is the account under which libvirt starts QEMU, which reads the key.
var qemuOwner = func() (uid, gid int, err error) {
	names := []string{"libvirt-qemu", "qemu"} // Debian, Ubuntu, Arch; RHEL, Fedora, SUSE
	if conf, err := os.ReadFile(qemuConfPath); err == nil {
		if m := qemuConfUser.FindSubmatch(conf); m != nil {
			names = []string{string(m[1])}
		}
	}
	for _, name := range names {
		u, err := user.Lookup(name)
		if err != nil {
			u, err = user.LookupId(name)
		}
		if err != nil {
			continue
		}
		uid, _ = strconv.Atoi(u.Uid)
		gid, _ = strconv.Atoi(u.Gid)
		return uid, gid, nil
	}
	return 0, 0, fmt.Errorf("the user of QEMU was not found (tried %s)", strings.Join(names, ", "))
}
