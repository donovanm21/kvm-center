package main

import (
	"crypto/x509"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
	"kvm-center/internal/revokedhost"
)

// revokedSerials reads the published list like an agent does.
func revokedSerials(t *testing.T, ca *ClusterCA) (*x509.RevocationList, string) {
	t.Helper()
	w := httptest.NewRecorder()
	handleCACRL(ca)(w, httptest.NewRequest("GET", "/api/ca/crl.pem", nil))
	if w.Code == http.StatusNoContent {
		return nil, ""
	}
	list, err := parseCRL(w.Body.Bytes(), ca.Cert())
	if err != nil {
		t.Fatalf("%d %v", w.Code, err)
	}
	var out []string
	for _, e := range list.RevokedCertificateEntries {
		out = append(out, e.SerialNumber.Text(16))
	}
	return list, strings.Join(out, " ")
}

func TestRevocationListGrows(t *testing.T) {
	dir := t.TempDir()
	ca, err := EnsureClusterCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := revokedSerials(t, ca); list != nil {
		t.Fatal("a list before anything was revoked")
	}
	if err := ca.Revoke("a1"); err != nil {
		t.Fatal(err)
	}
	first, _ := revokedSerials(t, ca)
	if ca, err = EnsureClusterCA(dir); err != nil { // the server restarts
		t.Fatal(err)
	}
	if err := ca.Revoke("a1", "0b2"); err != nil {
		t.Fatal(err)
	}
	second, serials := revokedSerials(t, ca)
	if serials != "a1 b2" || second.Number.Cmp(first.Number) <= 0 {
		t.Errorf("serials %q, number %v after %v", serials, second.Number, first.Number)
	}
	if second.ThisUpdate.After(time.Now().Add(-30*time.Minute)) || !second.NextUpdate.Equal(ca.Cert().NotAfter) {
		t.Errorf("valid from %v to %v", second.ThisUpdate, second.NextUpdate)
	}
	if err := ca.Revoke("a1"); err != nil {
		t.Fatal(err)
	}
	if third, _ := revokedSerials(t, ca); third.Number.Cmp(second.Number) != 0 {
		t.Error("a new list without a new entry")
	}
	if err := ca.Revoke("not hex"); err == nil {
		t.Error("an invalid serial number was accepted")
	}
	if err := os.WriteFile(ca.crlPath(), []byte("damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ca.Revoke("c3"); err == nil {
		t.Error("a damaged list was replaced by one without the earlier entries")
	}
}

// Agents need the name to close the connections that the host has open.
func TestRevocationListNamesTheHosts(t *testing.T) {
	ca, err := EnsureClusterCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ca.mu.Lock()
	err = ca.recordIssued(issuedCert{"hv01.example.test", "00a1", time.Now().Add(time.Hour)}, issuedCert{"hv02", "b2", time.Now().Add(time.Hour)})
	ca.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	for _, serial := range []string{"a1", "b2", "c3"} {
		if err := ca.Revoke(serial); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := revokedSerials(t, ca)
	var names []string
	for _, e := range list.RevokedCertificateEntries {
		names = append(names, revokedhost.Of(e))
	}
	if got := strings.Join(names, ","); got != "hv01.example.test,hv02," {
		t.Errorf("hosts on the list: %q", got)
	}
}

func TestRevokedAndRetiredHostsLoseTheirAccess(t *testing.T) {
	h := newIdentityHarness(t)
	h.s.useClusterCA(h.ca)
	for _, id := range []string{"hv01", "hv02", "hv03.example.test"} {
		if st, _ := h.post(h.enrol(id), report(id)); st != 200 {
			t.Fatal(id, st)
		}
	}
	serial := func(id string) string {
		n, _ := new(big.Int).SetString(h.s.hypervisorCerts[id].SerialHex, 16)
		return n.Text(16)
	}
	s1, s2, s3 := serial("hv01"), serial("hv02"), serial("hv03.example.test")
	known := func() string {
		w := httptest.NewRecorder()
		handleAgentSSHKnownHosts(h.s)(w, httptest.NewRequest("GET", "/api/agents/ssh-known-hosts", nil))
		return w.Body.String()
	}
	if !strings.Contains(h.authorizedKeys(), "KEY-hv01") || !strings.Contains(known(), "HOSTKEY-hv01") {
		t.Fatal("the keys were never published")
	}

	if err := h.s.revokeHypervisorCert("hv01", "test", "test"); err != nil {
		t.Fatal(err)
	}
	if _, got := revokedSerials(t, h.ca); got != s1 {
		t.Errorf("after revoking: %q, want %q", got, s1)
	}
	if strings.Contains(h.authorizedKeys(), "KEY-hv01") || strings.Contains(known(), "HOSTKEY-hv01") || !strings.Contains(h.authorizedKeys(), "KEY-hv02") {
		t.Errorf("SSH keys: %q, %q", h.authorizedKeys(), known())
	}

	// A leftover entry under the short name of a host must not take the host's certificate with it.
	h.s.hosts["hv03"] = &models.Host{ID: "hv03"}
	for _, id := range []string{"hv02", "hv03"} {
		w := httptest.NewRecorder()
		handleDeleteHost(h.s)(w, httptest.NewRequest("DELETE", "/api/hosts/"+id, nil))
		if w.Code != 200 {
			t.Fatal(id, w.Code, w.Body)
		}
	}
	if _, got := revokedSerials(t, h.ca); got != s1+" "+s2 || h.s.hypervisorCerts["hv03.example.test"] == nil {
		t.Errorf("after retiring: %q, want %q and not %q", got, s1+" "+s2, s3)
	}
}

func TestEarlierRevocationsArePublished(t *testing.T) {
	ca, err := EnsureClusterCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := newTestStore(t)
	s.hypervisorCerts["old"] = &models.HypervisorCert{HostID: "old", SerialHex: "aa", RevokedAt: time.Now()}
	s.hypervisorCerts["fine"] = &models.HypervisorCert{HostID: "fine", SerialHex: "bb"}
	s.useClusterCA(ca)
	if _, got := revokedSerials(t, ca); got != "aa" {
		t.Errorf("published %q", got)
	}
}

func TestRevocationThatCannotBePublishedIsReported(t *testing.T) {
	h := newIdentityHarness(t)
	h.s.useClusterCA(h.ca)
	h.enrol("hv01")
	if err := os.WriteFile(h.ca.crlPath(), []byte("damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.s.revokeHypervisorCert("hv01", "test", "test"); err == nil {
		t.Error("reported as revoked")
	}
	if h.s.hostRevoked("hv01") {
		t.Error("shows as revoked, but no hypervisor knows")
	}
}

// A host that enrolled again has an earlier certificate, valid for up to a
// year. Renewing must not end it, revoking the host must.
func TestEarlierCertificatesOfAHostAreRevokedToo(t *testing.T) {
	h := newIdentityHarness(t)
	// Issued by a server that kept no record.
	h.s.hypervisorCerts["hv01"] = &models.HypervisorCert{HostID: "hv01", SerialHex: "a1", NotAfter: time.Now().Add(time.Hour)}
	h.s.useClusterCA(h.ca)
	serial := func(id string) string { return h.s.hypervisorCerts[id].SerialHex }
	want := []string{"a1"}
	for range 2 {
		h.enrol("hv01")
		want = append(want, serial("hv01"))
	}
	h.enrol("hv02")
	other := serial("hv02")
	h.enrol("hv02")
	if _, got := revokedSerials(t, h.ca); got != "" {
		t.Fatalf("renewing revoked %q", got)
	}
	if err := h.s.revokeHypervisorCert("hv01", "test", "test"); err != nil {
		t.Fatal(err)
	}
	if _, got := revokedSerials(t, h.ca); got != strings.Join(want, " ") {
		t.Errorf("revoked %q, want %q", got, want)
	}

	h.enrol("hv01") // Back again, with a certificate that is not on the list.
	if _, got := revokedSerials(t, h.ca); strings.Contains(got, serial("hv01")) {
		t.Error("the new certificate is revoked")
	}
	if err := h.s.revokeCertsOfHost("hv02"); err != nil {
		t.Fatal(err)
	}
	if _, got := revokedSerials(t, h.ca); !strings.Contains(got, other) || !strings.Contains(got, serial("hv02")) {
		t.Errorf("after retiring: %q", got)
	}
}
