package main

import (
	"cmp"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kvm-center/internal/models"
)

// libvirt's connection between two hosts is protected by their enrolment
// certificates, but the memory and the disks of a VM travel beside it, from one
// QEMU to the other. QEMU encrypts them when both hosts have certificates for
// it.
//
// These come from a CA of their own. QEMU has to read its key, so a guest that
// breaks out of QEMU can too. A key of the cluster CA would let it into libvirt
// on every host; this one is good for nothing but the stream of a migration.

const (
	migrationCAName      = "kvm-center migration CA"
	migrationLeafTTL     = 90 * 24 * time.Hour
	migrationCAMinRemain = 365 * 24 * time.Hour
)

// ensureMigrationCA loads the CA or makes a new one. Unlike the cluster CA it
// can be replaced at any time: the hosts fetch new certificates by themselves.
func ensureMigrationCA(dir string) (*ClusterCA, error) {
	certPath, keyPath := filepath.Join(dir, "migration-ca.crt"), filepath.Join(dir, "migration-ca.key")
	ca, err := loadCA(certPath, keyPath)
	if err == nil && time.Until(ca.cert.NotAfter) > migrationCAMinRemain && ca.cert.CheckSignatureFrom(ca.cert) == nil && ca.key.PublicKey.Equal(ca.cert.PublicKey) {
		return ca, nil
	}
	if _, statErr := os.Stat(certPath); statErr == nil {
		log.Printf("migration ca: making a new one, hosts fetch new certificates by themselves (%v)", err)
	}
	if err := generateCA(certPath, keyPath, migrationCAName); err != nil {
		return nil, err
	}
	return loadCA(certPath, keyPath)
}

func (c *ClusterCA) fingerprint() string { return fingerprintSHA256(c.Cert().Raw) }

// signMigrationCSR issues the certificate that QEMU on a host uses, both when
// it sends and when it receives. The names in the request are those under which
// libvirt there announces itself to the sender.
func (c *ClusterCA) signMigrationCSR(csrPEM, hostID string, allowed func(name string) bool, addresses ...string) (string, error) {
	csr, err := parseCSR([]byte(csrPEM))
	if err != nil {
		return "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: hostID, Organization: []string{"KVM Center migrations"}},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(migrationLeafTTL),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{hostID},
	}
	for _, name := range csr.DNSNames {
		if !strings.EqualFold(name, hostID) {
			if !allowed(name) {
				return "", fmt.Errorf("%q is the name of another host", name)
			}
			tmpl.DNSNames = append(tmpl.DNSNames, name)
		}
	}
	for _, ip := range csr.IPAddresses {
		if !allowed(ip.String()) {
			return "", fmt.Errorf("%s is the address of another host", ip)
		}
		tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
	}
	for _, raw := range addresses {
		if ip := net.ParseIP(raw); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, csr.PublicKey, c.key)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), nil
}

// addMigrationTLS tells a certified agent which CA the hosts use for the stream
// of live migrations, and answers its request for a certificate.
func (s *Store) addMigrationTLS(reply map[string]any, p *models.TelemetryPayload) {
	if s.migrationCA == nil {
		return
	}
	s.mu.Lock()
	if h := s.hosts[p.HostID]; h != nil {
		h.MigrationCA = p.MigrationCA
		h.MigrationTLSNote = strings.ToValidUTF8(p.MigrationTLSNote[:min(len(p.MigrationTLSNote), 300)], "")
	}
	s.mu.Unlock()
	reply["migration_ca"] = s.migrationCA.fingerprint()
	if p.MigrationCSR == "" {
		return
	}
	cert, err := s.migrationCA.signMigrationCSR(p.MigrationCSR, p.HostID, func(name string) bool {
		s.mu.RLock()
		defer s.mu.RUnlock()
		for id, h := range s.hosts {
			if id != p.HostID && (sameAgentHost(id, name) || h.IP == name) {
				return false
			}
		}
		return true
	}, p.IP)
	if err != nil {
		if shouldLogTelemetry("migration-cert|" + p.HostID) {
			log.Printf("migration ca: no certificate for %s: %v", p.HostID, err)
		}
		return
	}
	log.Printf("migration ca: issued a certificate to %s", p.HostID)
	reply["migration_cert"], reply["migration_ca_cert"] = cert, string(s.migrationCA.CertPEM())
}

// streamTLSReady reports whether QEMU on a host has a certificate of the CA
// that is in use.
func (s *Store) streamTLSReady(hostID string) bool {
	h := s.GetHost(hostID)
	return h != nil && s.migrationCA != nil && h.MigrationCA == s.migrationCA.fingerprint()
}

// streamTLSProblems lists the hosts whose live migrations are not encrypted.
// A host without a peer has none, and one without an enrolment certificate has
// a warning of its own.
func (s *Store) streamTLSProblems() []HealthProblem {
	var out []HealthProblem
	enrolled := 0
	for _, h := range s.GetHosts() {
		if h == nil || !s.HostMTLSReady(h.ID) {
			continue
		}
		enrolled++
		if h.Status != models.HostOnline || s.telemetryUncertified(h.ID) || s.streamTLSReady(h.ID) || h.MigrationTLSNote == "off" {
			continue
		}
		out = append(out, HealthProblem{Severity: "amber", Source: "hypervisors", Resource: "host/" + h.ID,
			Summary: "Live migrations of this host send the memory of the VM unencrypted: " + cmp.Or(h.MigrationTLSNote, "the agent has not installed a certificate for it yet; upgrade it if this stays")})
	}
	if enrolled < 2 {
		return nil
	}
	return out
}

// setStreamTLS decides whether QEMU encrypts a migration. The caller of the API
// has no say in it.
func (s *Store) setStreamTLS(params map[string]string, source, destination string) {
	delete(params, "stream_tls")
	if s.streamTLSReady(source) && s.streamTLSReady(destination) {
		params["stream_tls"] = "yes"
	}
}
