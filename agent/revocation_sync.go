package main

// Installs the cluster CA's revocation list where libvirt reads it, so that
// hypervisors which were revoked or retired lose their access to this host.

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"kvm-center/internal/durable"
)

const revocationRefreshTick = time.Minute

// libvirt's standard paths.
var (
	libvirtCACertPath = "/etc/pki/CA/cacert.pem"
	libvirtCRLPath    = "/etc/pki/CA/cacrl.pem"
)

// loadLibvirtTLS makes the running libvirt read its TLS files again. VMs,
// migrations and open connections are not affected.
var loadLibvirtTLS = func() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := []string{"server-update-tls", "libvirtd"}
	if modularLibvirt() {
		args = []string{"-c", "virtproxyd:///system", "server-update-tls", "virtproxyd"}
	}
	out, err := exec.CommandContext(ctx, "virt-admin", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("virt-admin server-update-tls: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

type revocationSync struct {
	client *http.Client
	url    string
	// loaded is the number of the list that libvirt is known to use.
	loaded *big.Int
	// changed runs after a new list is in place.
	changed func()
}

func startRevocationSync(serverURL string) {
	if serverURL == "" {
		return
	}
	r := &revocationSync{
		client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: agentServerTLSConfig()}},
		url:    serverURL + "/api/ca/crl.pem",
		// The SSH keys of a revoked host go at the same time.
		changed: func() {
			for _, err := range []error{pullMigratorAuthorizedKeys(serverURL), pullKnownHosts(serverURL)} {
				if err != nil {
					log.Printf("revocations: SSH keys: %v", err)
				}
			}
		},
	}
	go func() {
		last := ""
		for {
			msg := ""
			if err := r.pull(); err != nil {
				msg = err.Error()
			}
			if msg != "" && msg != last {
				log.Printf("revocations: %s", msg)
			}
			last = msg
			time.Sleep(revocationRefreshTick)
		}
	}()
}

func (r *revocationSync) pull() error {
	caPEM, err := os.ReadFile(libvirtCACertPath)
	if err != nil {
		return nil // not enrolled: libvirt accepts nobody over TLS
	}
	block, _ := pem.Decode(caPEM)
	if block == nil {
		return fmt.Errorf("%s has no certificate", libvirtCACertPath)
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("%s: %w", libvirtCACertPath, err)
	}

	resp, err := r.client.Get(r.url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound {
		return nil // nothing revoked, or an older server
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	// The connection is not proof enough of who answers, the CA of this host is.
	list, err := parseRevocationList(data, ca)
	if err != nil {
		return fmt.Errorf("refused the server's list: %w", err)
	}
	if r.loaded != nil && r.loaded.Cmp(list.Number) == 0 {
		return nil
	}
	fresh := true
	if old, err := os.ReadFile(libvirtCRLPath); err == nil {
		// A list of another CA, from before this host was enrolled again, is replaced.
		if installed, err := parseRevocationList(old, ca); err == nil {
			switch installed.Number.Cmp(list.Number) {
			case 1:
				return errors.New("refused the server's list: it is older than the installed one")
			case 0:
				fresh = false
			}
		}
	}
	if fresh {
		tmp := libvirtCRLPath + ".tmp"
		if err := durable.WriteFile(tmp, data, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, libvirtCRLPath); err != nil {
			return err
		}
		log.Printf("revocations: installed a list of %d certificate(s)", len(list.RevokedCertificateEntries))
		r.changed()
	}
	if err := loadLibvirtTLS(); err != nil {
		return fmt.Errorf("%s is installed, but libvirt does not use it until its TLS service restarts: %w", libvirtCRLPath, err)
	}
	r.loaded = list.Number
	return nil
}

func parseRevocationList(data []byte, ca *x509.Certificate) (*x509.RevocationList, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("not PEM")
	}
	list, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		return nil, err
	}
	if list.Number == nil {
		return nil, errors.New("it has no number")
	}
	return list, list.CheckSignatureFrom(ca)
}
