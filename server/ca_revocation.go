package main

// Revocation list of the cluster CA. Hypervisors reach each other's libvirt
// with the certificates of this CA, and libvirt only refuses one that is on a
// list it can read. Agents fetch the list from /api/ca/crl.pem, check it
// against the CA on their host and install it.
//
// The list lives in the CA directory, next to the key that signs it, and is
// the only record of revoked certificates of hosts that are gone.

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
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
		if old.Number != nil && old.Number.Cmp(list.Number) >= 0 {
			list.Number = new(big.Int).Add(old.Number, big.NewInt(1))
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	added := false
	for _, text := range serials {
		serial, ok := new(big.Int).SetString(strings.TrimSpace(text), 16)
		if !ok {
			return fmt.Errorf("invalid serial number %q", text)
		}
		if !slices.ContainsFunc(list.RevokedCertificateEntries, func(e x509.RevocationListEntry) bool { return e.SerialNumber.Cmp(serial) == 0 }) {
			list.RevokedCertificateEntries = append(list.RevokedCertificateEntries, x509.RevocationListEntry{SerialNumber: serial, RevocationTime: now})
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
	if err := os.WriteFile(tmp, pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.crlPath())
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

// useClusterCA lets the store publish revocations, and publishes those that
// were made before there was a list.
func (s *Store) useClusterCA(ca *ClusterCA) {
	s.ca = ca
	var serials []string
	for _, cert := range s.listHypervisorCerts() {
		if cert.RevokedAt.Year() > 1 {
			serials = append(serials, cert.SerialHex)
		}
	}
	if err := s.publishRevoked(serials...); err != nil {
		log.Printf("ca: revoked certificates are not published, hypervisors still accept them: %v", err)
	}
}

func (s *Store) publishRevoked(serials ...string) error {
	if s.ca == nil || len(serials) == 0 {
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
