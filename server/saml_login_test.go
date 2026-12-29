package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"

	"kvm-center/internal/models"
)

// SAML sign-in, end to end through the real handlers, against an identity
// provider that signs real assertions. The SAML library decides who gets a
// session, so these run on every library update: the accepted cases catch an
// update that locks users out, the refused ones an update that lets them in.

const (
	samlTestBase  = "https://kvm.example.test"
	samlTestIDPID = "https://idp.example.test/metadata"
	samlTestSSO   = "https://idp.example.test/sso"
)

type samlTestIDP struct {
	t        *testing.T
	store    *Store
	provider string
	idp      *saml.IdentityProvider
}

func samlTestKeyPair(t *testing.T) (*rsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "idp.example.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return key, cert
}

func newSAMLTestIDP(t *testing.T) *samlTestIDP {
	t.Helper()
	store := newTestStore(t)
	store.SetFeatures(models.Features{PublicURL: samlTestBase + "/"})
	key, cert := samlTestKeyPair(t)
	p := &models.IdentityProvider{
		Kind: "saml", Name: "Test SSO", Enabled: true,
		SAML: &models.SAMLConfig{
			IDPEntityID: samlTestIDPID,
			SSOURL:      samlTestSSO,
			Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})),
			EmailAttr:   "mail",
		},
	}
	if err := store.CreateIDP(p); err != nil {
		t.Fatal(err)
	}
	mdURL, _ := url.Parse(samlTestIDPID)
	ssoURL, _ := url.Parse(samlTestSSO)
	return &samlTestIDP{t: t, store: store, provider: p.ID, idp: &saml.IdentityProvider{
		Key: key, Certificate: cert, MetadataURL: *mdURL, SSOURL: *ssoURL,
	}}
}

// GetServiceProvider hands the IdP the metadata the server really publishes.
func (f *samlTestIDP) GetServiceProvider(*http.Request, string) (*saml.EntityDescriptor, error) {
	rec := httptest.NewRecorder()
	handleSAMLMetadata(f.store)(rec, httptest.NewRequest(http.MethodGet,
		samlTestBase+"/api/auth/saml/metadata?provider="+f.provider, nil))
	if rec.Code != http.StatusOK {
		f.t.Fatalf("metadata: %d %s", rec.Code, rec.Body)
	}
	return samlsp.ParseMetadata(rec.Body.Bytes())
}

// authnRequest starts a sign-in at the server and gives the IdP's reading of
// the resulting redirect.
func (f *samlTestIDP) authnRequest() *saml.IdpAuthnRequest {
	f.t.Helper()
	f.idp.ServiceProviderProvider = f
	rec := httptest.NewRecorder()
	handleSAMLStart(f.store)(rec, httptest.NewRequest(http.MethodGet,
		samlTestBase+"/api/auth/saml/start?provider="+f.provider, nil))
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusFound || !strings.HasPrefix(loc, samlTestSSO+"?") {
		f.t.Fatalf("start: %d, Location %q", rec.Code, loc)
	}
	req, err := saml.NewIdpAuthnRequest(f.idp, httptest.NewRequest(http.MethodGet, loc, nil))
	if err != nil {
		f.t.Fatal(err)
	}
	if err := req.Validate(); err != nil {
		f.t.Fatalf("IdP refused our AuthnRequest: %v", err)
	}
	return req
}

func (f *samlTestIDP) assert(req *saml.IdpAuthnRequest) {
	f.t.Helper()
	if err := (saml.DefaultAssertionMaker{}).MakeAssertion(req, &saml.Session{
		ID: "session-1", CreateTime: time.Now(), ExpireTime: time.Now().Add(time.Hour),
		NameID: "bob-subject", UserName: "bob", UserEmail: "bob@example.test",
	}); err != nil {
		f.t.Fatal(err)
	}
}

// response signs the assertion and returns the XML the browser would post.
func (f *samlTestIDP) response(req *saml.IdpAuthnRequest) []byte {
	f.t.Helper()
	form, err := req.PostBinding()
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(form.SAMLResponse)
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

func (f *samlTestIDP) post(response []byte) *httptest.ResponseRecorder {
	return f.postAs(response, func(*http.Request) {})
}

func (f *samlTestIDP) postAs(response []byte, change func(*http.Request)) *httptest.ResponseRecorder {
	form := url.Values{"SAMLResponse": {base64.StdEncoding.EncodeToString(response)}}
	r := httptest.NewRequest(http.MethodPost,
		samlTestBase+"/api/auth/saml/acs?provider="+f.provider, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	change(r)
	rec := httptest.NewRecorder()
	handleSAMLACS(f.store)(rec, r)
	return rec
}

func samlSessionCookie(rec *httptest.ResponseRecorder) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c.Value
		}
	}
	return ""
}

func TestSAMLLoginAccepted(t *testing.T) {
	for name, prepare := range map[string]func(*saml.IdpAuthnRequest){
		// The login button: the response names the request it answers.
		"started at the server": func(*saml.IdpAuthnRequest) {},
		// An app tile at the IdP: there was no request to answer.
		"started at the IdP": func(req *saml.IdpAuthnRequest) { req.Request.ID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newSAMLTestIDP(t)
			req := f.authnRequest()
			prepare(req)
			f.assert(req)
			rec := f.post(f.response(req))
			if loc := rec.Header().Get("Location"); rec.Code != http.StatusFound || loc != "/" {
				t.Fatalf("login refused: %d, Location %q", rec.Code, loc)
			}
			if samlSessionCookie(rec) == "" {
				t.Fatal("no session cookie")
			}
			u := f.store.FindUserByExternalID(f.provider, "bob-subject")
			if u == nil {
				t.Fatal("user not provisioned")
			}
			if u.Username != "bob" || u.Email != "bob@example.test" {
				t.Errorf("provisioned %q <%s>", u.Username, u.Email)
			}
		})
	}
}

func TestSAMLLoginRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		request   func(*testing.T, *saml.IdpAuthnRequest) // before signing
		tamper    func([]byte) []byte                     // after signing
		wantError string
	}{
		"altered after signing": {
			tamper: func(b []byte) []byte {
				return bytes.ReplaceAll(b, []byte("bob-subject"), []byte("eve-subject"))
			},
			wantError: "signature",
		},
		"signed by another key": {
			request: func(t *testing.T, req *saml.IdpAuthnRequest) {
				other := *req.IDP
				other.Key, other.Certificate = samlTestKeyPair(t)
				req.IDP = &other
			},
			wantError: "signature",
		},
		"for another service": {
			request: func(_ *testing.T, req *saml.IdpAuthnRequest) {
				req.Assertion.Conditions.AudienceRestrictions[0].Audience.Value = "https://other.example.test"
			},
			wantError: "AudienceRestriction",
		},
		"for no named service": {
			request: func(_ *testing.T, req *saml.IdpAuthnRequest) {
				req.Assertion.Conditions.AudienceRestrictions = nil
			},
			wantError: "AudienceRestriction",
		},
		"without a bearer confirmation": {
			request: func(_ *testing.T, req *saml.IdpAuthnRequest) {
				req.Assertion.Subject.SubjectConfirmations = nil
			},
			wantError: "SubjectConfirmation",
		},
		"expired": {
			request: func(_ *testing.T, req *saml.IdpAuthnRequest) {
				past := time.Now().Add(-time.Hour)
				req.Assertion.Conditions.NotOnOrAfter = past
				req.Assertion.Subject.SubjectConfirmations[0].SubjectConfirmationData.NotOnOrAfter = past
			},
			wantError: "expired",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSAMLTestIDP(t)
			req := f.authnRequest()
			f.assert(req)
			if tc.request != nil {
				tc.request(t, req)
			}
			raw := f.response(req)
			if tc.tamper != nil {
				changed := tc.tamper(raw)
				if bytes.Equal(changed, raw) {
					t.Fatal("tampering changed nothing")
				}
				raw = changed
			}
			rec := f.post(raw)
			if samlSessionCookie(rec) != "" {
				t.Fatal("a session was issued")
			}
			loc, err := url.Parse(rec.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if got := loc.Query().Get("oidc_error"); !strings.Contains(strings.ToLower(got), strings.ToLower(tc.wantError)) {
				t.Errorf("error %q does not mention %q", got, tc.wantError)
			}
			for _, sub := range []string{"bob-subject", "eve-subject"} {
				if f.store.FindUserByExternalID(f.provider, sub) != nil {
					t.Errorf("%s was provisioned", sub)
				}
			}
		})
	}
}

// Another service of the same identity provider holds an assertion that its
// user gave it, and sends it here under that service's own address.
func TestSAMLAssertionForAnotherServiceIsRefusedUnderItsAddress(t *testing.T) {
	const other = "https://other.example.test"
	for name, change := range map[string]func(*http.Request){
		"Host":             func(r *http.Request) { r.Host = "other.example.test" },
		"X-Forwarded-Host": func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "other.example.test") },
	} {
		for _, entityID := range []string{"", "kvm-center"} {
			t.Run(name+" entity ID "+entityID, func(t *testing.T) {
				f := newSAMLTestIDP(t)
				if err := f.store.UpdateIDP(f.provider, func(p *models.IdentityProvider) error { p.SAML.SPEntityID = entityID; return nil }); err != nil {
					t.Fatal(err)
				}
				req := f.authnRequest()
				acs := other + "/api/auth/saml/acs?provider=" + f.provider
				req.ACSEndpoint.Location, req.Request.AssertionConsumerServiceURL = acs, acs
				f.assert(req)
				req.Assertion.Conditions.AudienceRestrictions[0].Audience.Value = other + "/api/auth/saml/metadata?provider=" + f.provider
				rec := f.postAs(f.response(req), change)
				if samlSessionCookie(rec) != "" {
					t.Fatal("a session was issued")
				}
				if loc := rec.Header().Get("Location"); !strings.Contains(loc, "oidc_error=") {
					t.Errorf("Location %q", loc)
				}
			})
		}
	}
}

func TestSAMLNeedsItsOwnAddress(t *testing.T) {
	f := newSAMLTestIDP(t)
	f.store.SetFeatures(models.Features{})
	start := func() string {
		rec := httptest.NewRecorder()
		handleSAMLStart(f.store)(rec, httptest.NewRequest(http.MethodGet, samlTestBase+"/api/auth/saml/start?provider="+f.provider, nil))
		return rec.Header().Get("Location")
	}
	if loc := start(); !strings.Contains(loc, "Public+URL") {
		t.Errorf("without an address: %q", loc)
	}
	if err := f.store.UpdateIDP(f.provider, func(p *models.IdentityProvider) error { p.SAML.SPEntityID = "kvm-center"; return nil }); err != nil {
		t.Fatal(err)
	}
	if loc := start(); !strings.HasPrefix(loc, samlTestSSO+"?") {
		t.Errorf("with an entity ID: %q", loc)
	}
}
