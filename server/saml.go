package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"

	"kvm-center/internal/models"
)

// SAML 2.0 SP-initiated sign-in.
//
// We don't sign our own AuthnRequests — many IdPs don't require it, and
// skipping SP signing keeps config ("just paste your metadata URL") down
// to two copy-paste steps. IdP assertions are still fully verified
// against the configured IdP signing certificate.

var samlHTTPClient = &http.Client{Timeout: 15 * time.Second}

// samlServiceProvider describes this server to the SAML library, which accepts
// an assertion only when it is addressed to that description. The address must
// not come from the request alone: whoever sends an assertion also chooses the
// Host header, and could present one that was issued to another service.
func samlServiceProvider(store *Store, r *http.Request, p *models.IdentityProvider) (*saml.ServiceProvider, error) {
	base := strings.TrimRight(strings.TrimSpace(store.GetFeatures().PublicURL), "/")
	if p.SAML != nil && p.SAML.SPEntityID != "" {
		// The entity ID says who an assertion is for.
		base = absoluteURL(r, "")
	}
	if base == "" {
		return nil, errors.New("SAML sign-in needs this server's Public URL (Settings → General, or KVM_CENTER_PUBLIC_URL) or an SP entity ID in the provider's settings")
	}
	return buildServiceProvider(p.SAML, base, p.ID)
}

// buildServiceProvider constructs a crewjam/saml ServiceProvider from
// our config + the public URL of this server.
func buildServiceProvider(cfg *models.SAMLConfig, baseURL, providerID string) (*saml.ServiceProvider, error) {
	if cfg == nil {
		return nil, errors.New("no saml config")
	}

	acsURL, err := url.Parse(baseURL + "/api/auth/saml/acs?provider=" + url.QueryEscape(providerID))
	if err != nil {
		return nil, err
	}
	metadataURL, err := url.Parse(baseURL + "/api/auth/saml/metadata?provider=" + url.QueryEscape(providerID))
	if err != nil {
		return nil, err
	}

	entityID := cfg.SPEntityID
	if entityID == "" {
		entityID = metadataURL.String()
	}

	sp := &saml.ServiceProvider{
		EntityID:          entityID,
		AcsURL:            *acsURL,
		MetadataURL:       *metadataURL,
		AuthnNameIDFormat: saml.UnspecifiedNameIDFormat,
		AllowIDPInitiated: true,
		ValidateRequestID: samlAnswersRequest(providerID),
		ReplayCache:       samlUsed.scope(providerID),
	}

	// Attach the IdP metadata. Prefer MetadataURL (auto-refresh on demand);
	// fall back to the manual entity_id + sso_url + cert triple.
	if cfg.MetadataURL != "" {
		md, err := fetchIDPMetadata(cfg.MetadataURL)
		if err != nil {
			return nil, err
		}
		sp.IDPMetadata = md
	} else {
		if cfg.IDPEntityID == "" || cfg.SSOURL == "" || cfg.Certificate == "" {
			return nil, errors.New("saml provider requires either metadata_url or (idp_entity_id + sso_url + certificate)")
		}
		cert, err := parseCert(cfg.Certificate)
		if err != nil {
			return nil, err
		}
		sp.IDPMetadata = &saml.EntityDescriptor{
			EntityID: cfg.IDPEntityID,
			IDPSSODescriptors: []saml.IDPSSODescriptor{{
				SSODescriptor: saml.SSODescriptor{
					RoleDescriptor: saml.RoleDescriptor{
						KeyDescriptors: []saml.KeyDescriptor{{
							Use: "signing",
							KeyInfo: saml.KeyInfo{
								X509Data: saml.X509Data{
									X509Certificates: []saml.X509Certificate{{Data: base64FromPEM(cfg.Certificate)}},
								},
							},
						}},
					},
				},
				SingleSignOnServices: []saml.Endpoint{{
					Binding:  saml.HTTPRedirectBinding,
					Location: cfg.SSOURL,
				}},
			}},
		}
		_ = cert // parsed only to validate shape
	}

	// We do not sign AuthnRequests, so no SP key/cert is needed — leave the
	// SP.Key / SP.Certificate fields nil. crewjam/saml tolerates that and
	// produces unsigned requests, which most IdPs accept by default.
	return sp, nil
}

const (
	samlMetadataKept = 5 * time.Minute
	samlMetadataMax  = 10 << 20 // some federations publish many providers in one document
)

// samlMetadata keeps what the metadata URLs last answered, since every step of
// a sign-in needs it. A failure is kept for a moment only.
var samlMetadata = struct {
	mu sync.Mutex
	m  map[string]samlMetadataAnswer
}{m: map[string]samlMetadataAnswer{}}

type samlMetadataAnswer struct {
	body  []byte
	err   error
	until time.Time
}

func fetchIDPMetadata(u string) (*saml.EntityDescriptor, error) {
	samlMetadata.mu.Lock()
	answer := samlMetadata.m[u]
	samlMetadata.mu.Unlock()
	if !time.Now().Before(answer.until) {
		answer.body, answer.err = loadIDPMetadata(u)
		kept := samlMetadataKept
		if answer.err != nil {
			kept = 5 * time.Second
		}
		answer.until = time.Now().Add(kept)
		samlMetadata.mu.Lock()
		samlMetadata.m[u] = answer
		samlMetadata.mu.Unlock()
	}
	if answer.err != nil {
		return nil, answer.err
	}
	md, err := samlsp.ParseMetadata(answer.body)
	if err != nil {
		return nil, fmt.Errorf("parse metadata: %w", err)
	}
	return md, nil
}

func loadIDPMetadata(u string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, fmt.Errorf("metadata URL: %w", err)
	}
	resp, err := samlHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch metadata: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("metadata endpoint returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, samlMetadataMax+1))
	if err != nil {
		return nil, fmt.Errorf("fetch metadata: %w", err)
	}
	if len(body) > samlMetadataMax {
		return nil, errors.New("the metadata is larger than 10 MB")
	}
	return body, nil
}

func parseCert(pemText string) (*x509.Certificate, error) {
	pemText = strings.TrimSpace(pemText)
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("certificate is not valid PEM")
	}
	return x509.ParseCertificate(block.Bytes)
}

// base64FromPEM strips PEM armour and returns the base64 body (which is
// exactly what goes inside <ds:X509Certificate>).
func base64FromPEM(pemText string) string {
	out := strings.Builder{}
	for _, line := range strings.Split(pemText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "-----") {
			continue
		}
		out.WriteString(line)
	}
	return out.String()
}
