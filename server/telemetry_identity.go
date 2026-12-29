package main

// Agent identity on the telemetry channel.
//
// Telemetry is what tells the server where a host's agent lives, which SSH
// keys the fleet should trust, and (in the reply) hands agents the secret
// that authenticates server→agent commands. All three are only exchanged
// with a caller that proves its host_id using the leaf certificate the
// cluster CA issued at enrolment, presented as a TLS client certificate.
//
// Agents that predate this check don't present a certificate. So a server
// upgrade doesn't take the fleet offline, a host the server already knows may
// keep reporting inventory from its recorded address, but such a report can't
// move the host, publish keys or obtain the secret. Those agents keep working
// from the secret they cached earlier. The first certified report from a host
// ends that allowance for it.

import (
	"crypto/tls"
	"errors"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"kvm-center/internal/models"
)

const (
	AuditAgentSecretRotate = "agents.rotate_secret"

	// consoleSecretSignOverlap is how long the server keeps signing with the
	// outgoing secret after a rotation. Agents pick up the new secret on
	// their next report (15 s by default) and accept the old one for
	// 10 minutes after that, so this must stay below 10 minutes minus
	// consoleTokenTTL.
	consoleSecretSignOverlap = 3 * time.Minute
)

// unenrolledAgentsAllowed reports the operator override for development,
// demos and servers that can't receive client certificates (-no-tls, or
// behind a TLS-terminating proxy). It lets uncertified callers register and
// move hosts. It never releases the secret or accepts SSH keys.
func unenrolledAgentsAllowed() bool {
	return os.Getenv("KVM_CENTER_ALLOW_UNENROLLED_AGENTS") == "1"
}

// certifiedAgentHost returns the host_id proven by the request's client
// certificate, or "" if there is none. The TLS layer has already verified the
// chain; this also requires the certificate to be the one currently on record
// for the host, so revoked and superseded certificates don't count.
func (s *Store) certifiedAgentHost(r *http.Request) string {
	return s.certifiedTLSHost(r.TLS)
}

// certifiedTLSHost is certifiedAgentHost for a bare connection state.
func (s *Store) certifiedTLSHost(state *tls.ConnectionState) string {
	if state == nil || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return ""
	}
	leaf := state.VerifiedChains[0][0]
	cn := strings.TrimSpace(leaf.Subject.CommonName)
	if cn == "" || leaf.SerialNumber == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.hypervisorHasActiveCert(cn) || !strings.EqualFold(s.hypervisorCerts[cn].SerialHex, leaf.SerialNumber.Text(16)) {
		return ""
	}
	return cn
}

// sameAgentHost reports whether a certificate's host_id covers a reported
// one. Short and fully-qualified forms match only through the operator's
// configured cluster domain, never on the short name alone.
func sameAgentHost(certHost, reported string) bool {
	canon := func(id string) string {
		id = strings.ToLower(strings.TrimSpace(id))
		dom := strings.ToLower(strings.Trim(strings.TrimSpace(os.Getenv("KVM_CENTER_CLUSTER_DOMAIN")), "."))
		if dom != "" {
			id = strings.TrimSuffix(id, "."+dom)
		}
		return id
	}
	return certHost != "" && canon(certHost) == canon(reported)
}

// admitTelemetry decides whether a report may be applied and whether its
// sender is certified. For an uncertified sender it strips the fields that
// carry trust. p.IP must already be the connection's address.
func (s *Store) admitTelemetry(p *models.TelemetryPayload, certHost string) (certified bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.telemetryIdentity == nil {
		s.telemetryIdentity = map[string]string{}
	}
	if sameAgentHost(certHost, p.HostID) {
		s.telemetryIdentity[p.HostID] = certHost
		return true, nil
	}

	if s.certificateRevoked(p.HostID) {
		return false, errRevokedHost
	}
	p.MigratorPubkey = ""
	p.SSHHostKeys = nil
	p.MigrationCA, p.MigrationCSR, p.MigrationTLSNote = "", "", ""
	if seen := s.telemetryIdentity[p.HostID]; seen != "" && s.hypervisorHasActiveCert(seen) {
		return false, errors.New("this host reports with its enrolment certificate; a report without it is refused")
	}
	if !unenrolledAgentsAllowed() {
		h := s.hosts[p.HostID]
		if h == nil {
			return false, errors.New("unknown host; enrol it with install.sh so the agent can present its certificate")
		}
		if h.IP != p.IP || h.AgentPort != p.AgentPort {
			return false, errors.New("address differs from the one on record; upgrade or re-enrol the agent so it can present its certificate")
		}
	}
	s.telemetryIdentity[p.HostID] = ""
	return false, nil
}

var errRevokedHost = errors.New("the certificate of this host is revoked; re-enrol it with install.sh")

// certificateRevoked reports whether an administrator revoked the certificate
// on record for a host. What agents without a certificate may do is not meant
// for such a host. The caller holds s.mu.
func (s *Store) certificateRevoked(hostID string) bool {
	for id, cert := range s.hypervisorCerts {
		if sameAgentHost(id, hostID) && cert.RevokedAt.Year() > 1 {
			return true
		}
	}
	return false
}

// hostRevoked is certificateRevoked for callers that don't hold s.mu.
func (s *Store) hostRevoked(hostID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.certificateRevoked(hostID)
}

// reportsWithCertificate reports whether a host has sent certified telemetry
// since startup and its certificate is still active. A caller that only names
// such a host is not that host.
func (s *Store) reportsWithCertificate(hostID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for reported, certHost := range s.telemetryIdentity {
		if certHost != "" && sameAgentHost(reported, hostID) && s.hypervisorHasActiveCert(certHost) {
			return true
		}
	}
	return false
}

// telemetryUncertified reports whether a host's latest accepted report came
// without a certificate. False when it hasn't reported since startup.
func (s *Store) telemetryUncertified(hostID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cert, seen := s.telemetryIdentity[hostID]
	return seen && cert == ""
}

// hostsWithoutCertifiedTelemetry lists hosts that haven't sent a certified
// report since startup, and so would not receive a rotated secret.
func (s *Store) hostsWithoutCertifiedTelemetry() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []string{}
	for id := range s.hosts {
		if s.telemetryIdentity[id] == "" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// rotateConsoleSecret replaces the shared agent secret and saves it.
func (s *Store) rotateConsoleSecret() error {
	old := s.GetOrCreateConsoleSecret()
	next, err := newConsoleSecret()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.consoleSecretPrev, s.consoleSecretRotated = old, time.Now()
	s.consoleSecret = next
	s.mu.Unlock()
	s.Save()
	return nil
}

// agentSigningSecret is the secret to sign agent-bound requests and console
// tokens with. Just after a rotation that is still the outgoing one, which
// every agent accepts whether or not it has reported in since.
func (s *Store) agentSigningSecret() string {
	s.mu.RLock()
	prev, rotated := s.consoleSecretPrev, s.consoleSecretRotated
	s.mu.RUnlock()
	if prev != "" && time.Since(rotated) < consoleSecretSignOverlap {
		return prev
	}
	return s.GetOrCreateConsoleSecret()
}

// handleAgentSecretRotate — POST /api/admin/agent-secret/rotate[?force=1].
// Hosts that don't report with a certificate can't receive the new secret and
// would reject every later command, so it refuses while any exist.
func handleAgentSecretRotate(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "POST only")
			return
		}
		missing := store.hostsWithoutCertifiedTelemetry()
		if len(missing) > 0 && r.URL.Query().Get("force") != "1" {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":             "some hosts haven't reported with their certificate and would stop accepting commands; upgrade or enrol them first, or retry with ?force=1",
				"uncertified_hosts": missing,
			})
			return
		}
		if err := store.rotateConsoleSecret(); err != nil {
			audit(store, r, AuditAgentSecretRotate, "agent-secret", nil, false, err.Error())
			writeError(w, http.StatusInternalServerError, "rotate: "+err.Error())
			return
		}
		audit(store, r, AuditAgentSecretRotate, "agent-secret", map[string]string{"uncertified_hosts": strings.Join(missing, ",")}, true, "")
		log.Printf("agent-secret: rotated (%d host(s) without certified telemetry)", len(missing))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "uncertified_hosts": missing})
	}
}
