package main

// Revocation list of the cluster CA. Hypervisors reach each other's libvirt
// with the certificates of this CA, and libvirt only refuses one that is on a
// list it can read. Agents fetch the list from /api/ca/crl.pem, check it
// against the CA on their host and install it.
//
// The list lives in the CA directory, next to the key that signs it, and is
// the only record of revoked certificates of hosts that are gone.

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"kvm-center/internal/durable"
	"kvm-center/internal/revokedhost"
)

func (c *ClusterCA) crlPath() string { return filepath.Join(filepath.Dir(c.certPath), "crl.pem") }

// CRL returns the revocation list in PEM form, or nil while nothing was revoked.
func (c *ClusterCA) CRL() ([]byte, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	data, err := os.ReadFile(c.crlPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// Revoke adds certificates to the revocation list, given their serial numbers
// in hex. It returns once the new list is on disk.
func (c *ClusterCA) Revoke(serials ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UTC()
	list := &x509.RevocationList{
		// The number only has to grow, also after the restore of a backup.
		Number: big.NewInt(now.UnixMilli()),
		// Before now, since a host whose clock is behind refuses a newer list,
		// and every connection with it. The list must not run out by itself.
		ThisUpdate: now.Add(-time.Hour),
		NextUpdate: c.cert.NotAfter,
	}
	data, err := os.ReadFile(c.crlPath())
	if err == nil {
		old, err := parseCRL(data, c.cert)
		if err != nil {
			return fmt.Errorf("%s: %w", c.crlPath(), err)
		}
		list.RevokedCertificateEntries = old.RevokedCertificateEntries
		for i, e := range old.RevokedCertificateEntries {
			// Only these are written, not the ones that were read.
			list.RevokedCertificateEntries[i].ExtraExtensions = revokedhost.Find(e)
		}
		if old.Number != nil && old.Number.Cmp(list.Number) >= 0 {
			list.Number = new(big.Int).Add(old.Number, big.NewInt(1))
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	issued, err := c.issued()
	if err != nil {
		log.Printf("ca: the revocation list does not name the hosts: %v", err)
	}
	added := false
	for _, text := range serials {
		serial, ok := new(big.Int).SetString(strings.TrimSpace(text), 16)
		if !ok {
			return fmt.Errorf("invalid serial number %q", text)
		}
		if !slices.ContainsFunc(list.RevokedCertificateEntries, func(e x509.RevocationListEntry) bool { return e.SerialNumber.Cmp(serial) == 0 }) {
			entry := x509.RevocationListEntry{SerialNumber: serial, RevocationTime: now}
			if i := slices.IndexFunc(issued, func(rec issuedCert) bool { return sameSerial(rec.Serial, serial) }); i >= 0 {
				host, err := revokedhost.Extension(issued[i].Host)
				if err != nil {
					return fmt.Errorf("sign revocation list: %w", err)
				}
				entry.ExtraExtensions = []pkix.Extension{host}
			}
			list.RevokedCertificateEntries = append(list.RevokedCertificateEntries, entry)
			added = true
		}
	}
	if !added {
		return nil
	}
	der, err := x509.CreateRevocationList(rand.Reader, list, c.cert, c.key)
	if err != nil {
		return fmt.Errorf("sign revocation list: %w", err)
	}
	tmp := c.crlPath() + ".tmp"
	if err := durable.WriteFile(tmp, pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.crlPath())
}

func sameSerial(text string, serial *big.Int) bool {
	n, ok := new(big.Int).SetString(strings.TrimSpace(text), 16)
	return ok && n.Cmp(serial) == 0
}

// issuedCert is one line of issued.jsonl, the CA's record of hypervisor
// certificates. The store keeps only the newest one of a host. An earlier one
// is valid until it expires, so it has to be revoked together with it.
type issuedCert struct {
	Host     string    `json:"host"`
	Serial   string    `json:"serial"`
	NotAfter time.Time `json:"not_after"`
}

func (c *ClusterCA) issuedPath() string {
	return filepath.Join(filepath.Dir(c.certPath), "issued.jsonl")
}

// issued reads the record. The caller holds c.mu.
func (c *ClusterCA) issued() ([]issuedCert, error) {
	data, err := os.ReadFile(c.issuedPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []issuedCert
	for dec := json.NewDecoder(bytes.NewReader(data)); err == nil; {
		var rec issuedCert
		if err = dec.Decode(&rec); err == nil {
			out = append(out, rec)
		}
	}
	if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", c.issuedPath(), err)
	}
	return out, nil
}

// recordIssued adds certificates that are not on record, and drops expired
// ones. The caller holds c.mu for writing.
func (c *ClusterCA) recordIssued(certs ...issuedCert) error {
	known, err := c.issued()
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	enc, seen, now := json.NewEncoder(&buf), map[string]bool{}, time.Now()
	for _, rec := range append(known, certs...) {
		if seen[rec.Serial] || now.After(rec.NotAfter) {
			continue
		}
		seen[rec.Serial] = true
		if err := enc.Encode(rec); err != nil {
			return err
		}
	}
	tmp := c.issuedPath() + ".tmp"
	if err := durable.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, c.issuedPath())
}

// serialsOf lists the certificates on record for these host names.
func (c *ClusterCA) serialsOf(hosts ...string) ([]string, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	all, err := c.issued()
	var out []string
	for _, rec := range all {
		if slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, rec.Host) }) {
			out = append(out, rec.Serial)
		}
	}
	return out, err
}

func parseCRL(data []byte, ca *x509.Certificate) (*x509.RevocationList, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "X509 CRL" {
		return nil, errors.New("not a revocation list")
	}
	list, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		return nil, err
	}
	return list, list.CheckSignatureFrom(ca)
}

// useClusterCA lets the store publish revocations. It publishes those that
// were made before there was a list, and records the certificates that were
// issued before there was a record.
func (s *Store) useClusterCA(ca *ClusterCA) {
	s.ca = ca
	var serials []string
	var issued []issuedCert
	for _, cert := range s.listHypervisorCerts() {
		issued = append(issued, issuedCert{cert.HostID, cert.SerialHex, cert.NotAfter})
		if cert.RevokedAt.Year() > 1 {
			serials = append(serials, cert.SerialHex)
		}
	}
	ca.mu.Lock()
	err := ca.recordIssued(issued...)
	ca.mu.Unlock()
	if err != nil {
		log.Printf("ca: issued certificates are not recorded: %v", err)
	}
	if len(serials) == 0 {
		return
	}
	if err := ca.Revoke(serials...); err != nil {
		log.Printf("ca: revoked certificates are not published, hypervisors still accept them: %v", err)
	}
}

// publishRevoked puts every certificate of these hosts on the list. The
// caller holds s.mu.
func (s *Store) publishRevoked(hosts ...string) error {
	if s.ca == nil {
		return nil
	}
	serials, err := s.ca.serialsOf(hosts...)
	if err != nil {
		return err
	}
	for _, id := range hosts {
		if c := s.hypervisorCerts[id]; c != nil {
			serials = append(serials, c.SerialHex)
		}
	}
	if len(serials) == 0 {
		return nil
	}
	return s.ca.Revoke(serials...)
}

// GET /api/ca/crl.pem — public like the CA bundle. 204 while nothing was revoked.
func handleCACRL(ca *ClusterCA) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := ca.CRL()
		if err != nil {
			log.Printf("ca: %v", err)
			writeError(w, http.StatusInternalServerError, "cannot read the revocation list")
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		if data == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		_, _ = w.Write(data)
	}
}
