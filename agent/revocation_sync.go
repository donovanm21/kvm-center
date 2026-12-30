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
	"kvm-center/internal/revokedhost"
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
	_, err := virtAdmin(ctx, "server-update-tls", tlsDaemon())
	return err
}

// closeLibvirtConnections ends the open TLS connections of these hosts: libvirt
// checks a certificate only when a connection begins.
var closeLibvirtConnections = func(hosts map[string]bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	daemon := tlsDaemon()
	list, err := virtAdmin(ctx, "client-list", daemon)
	if err != nil {
		return err
	}
	var failed []error
	for _, line := range strings.Split(list, "\n") {
		client := strings.Fields(line)
		if len(client) < 2 || client[1] != "tls" {
			continue
		}
		info, err := virtAdmin(ctx, "client-info", daemon, client[0])
		if err != nil {
			continue // it is gone
		}
		host := connectionHost(info)
		if !hosts[strings.ToLower(host)] {
			continue
		}
		if _, err := virtAdmin(ctx, "client-disconnect", daemon, client[0]); err != nil {
			failed = append(failed, err)
			continue
		}
		log.Printf("revocations: closed a connection of %s", host)
	}
	return errors.Join(failed...)
}

// connectionHost finds the name in the certificate of a libvirt connection.
func connectionHost(info string) string {
	for _, line := range strings.Split(info, "\n") {
		key, dn, _ := strings.Cut(line, ":")
		if strings.TrimSpace(key) != "tls_x509_dname" {
			continue
		}
		for _, part := range strings.Split(dn, ",") {
			if name, ok := strings.CutPrefix(strings.TrimSpace(part), "CN="); ok {
				return name
			}
		}
	}
	return ""
}

// tlsDaemon is the daemon, and the name of its server, that takes remote
// connections.
func tlsDaemon() string {
	if modularLibvirt() {
		return "virtproxyd"
	}
	return "libvirtd"
}

// virtAdmin speaks to that daemon. virtproxyd stands in for libvirtd and uses
// its sockets, so the address is the same; virtproxyd:///system leads nowhere.
func virtAdmin(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "virt-admin", append([]string{"-c", "libvirtd:///system"}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("virt-admin %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

type revocationSync struct {
	client *http.Client
	url    string
	// loaded is the number of the list that libvirt is known to use.
	loaded *big.Int
	// revoked are the hosts on it whose connections are still to be closed.
	revoked map[string]bool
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
	var known []x509.RevocationListEntry
	if old, err := os.ReadFile(libvirtCRLPath); err == nil {
		// A list of another CA, from before this host was enrolled again, is replaced.
		if installed, err := parseRevocationList(old, ca); err == nil {
			switch installed.Number.Cmp(list.Number) {
			case 1:
				return errors.New("refused the server's list: it is older than the installed one")
			case 0:
				fresh = false
			}
			known = installed.RevokedCertificateEntries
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
		r.revoked = hostsAdded(r.revoked, known, list.RevokedCertificateEntries)
	}
	if err := loadLibvirtTLS(); err != nil {
		return fmt.Errorf("%s is installed, but libvirt does not use it until its TLS service restarts: %w", libvirtCRLPath, err)
	}
	if len(r.revoked) > 0 {
		if err := closeLibvirtConnections(r.revoked); err != nil {
			return fmt.Errorf("open connections of revoked hosts: %w", err)
		}
		r.revoked = nil
	}
	r.loaded = list.Number
	return nil
}

// hostsAdded adds the hosts of the entries that are not in known. A host that
// was enrolled again has a new certificate and an old one on the list: only when
// that one is added, its connections are closed.
func hostsAdded(hosts map[string]bool, known, entries []x509.RevocationListEntry) map[string]bool {
	old := map[string]bool{}
	for _, e := range known {
		old[e.SerialNumber.String()] = true
	}
	for _, e := range entries {
		if host := revokedhost.Of(e); host != "" && !old[e.SerialNumber.String()] {
			if hosts == nil {
				hosts = map[string]bool{}
			}
			hosts[strings.ToLower(host)] = true
		}
	}
	return hosts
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
