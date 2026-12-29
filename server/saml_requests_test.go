package main

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/crewjam/saml"
)

func samlLoginError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	msg := loc.Query().Get("oidc_error")
	if signedIn := samlSessionCookie(rec) != ""; signedIn == (msg != "") {
		t.Fatalf("signed in %v, error %q", signedIn, msg)
	}
	return msg
}

func TestSAMLAssertionSignsInOnce(t *testing.T) {
	for name, id := range map[string]func(string) string{
		"started at the server": func(id string) string { return id },
		"started at the IdP":    func(string) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newSAMLTestIDP(t)
			req := f.authnRequest()
			req.Request.ID = id(req.Request.ID)
			f.assert(req)
			response := f.response(req)
			if msg := samlLoginError(t, f.post(response)); msg != "" {
				t.Fatalf("refused: %s", msg)
			}
			if msg := samlLoginError(t, f.post(response)); !strings.Contains(msg, "already been used") {
				t.Errorf("second time: %q", msg)
			}
		})
	}
}

func TestSAMLResponseAnswersARequestOfThisServer(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*samlTestIDP, *saml.IdpAuthnRequest)
		want   string
	}{
		"unknown request": {func(_ *samlTestIDP, r *saml.IdpAuthnRequest) { r.Request.ID = "id-0123456789" }, "no current sign-in request"},
		"of another provider": {func(_ *samlTestIDP, r *saml.IdpAuthnRequest) {
			r.Request.ID = newSAMLRequestID("another", time.Now())
		}, "no current sign-in request"},
		"too old": {func(f *samlTestIDP, r *saml.IdpAuthnRequest) {
			r.Request.ID = newSAMLRequestID(f.provider, time.Now().Add(-samlRequestLifetime-time.Minute))
		}, "no current sign-in request"},
		"assertion of another request": {func(f *samlTestIDP, r *saml.IdpAuthnRequest) {
			f.assert(r)
			r.Assertion.Subject.SubjectConfirmations[0].SubjectConfirmationData.InResponseTo = newSAMLRequestID(f.provider, time.Now())
		}, "different requests"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSAMLTestIDP(t)
			req := f.authnRequest()
			c.change(f, req)
			if req.Assertion == nil {
				f.assert(req)
			}
			if msg := samlLoginError(t, f.post(f.response(req))); !strings.Contains(msg, c.want) {
				t.Errorf("error %q does not mention %q", msg, c.want)
			}
		})
	}
}

func TestSAMLUsedAssertionsAreForgottenWhenTheyExpire(t *testing.T) {
	var used samlUsedAssertions
	one, two := used.scope("one"), used.scope("two")
	if err := one.Consume("a", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := two.Consume("a", time.Now().Add(time.Hour)); err != nil {
		t.Errorf("same ID of another provider: %v", err)
	}
	if len(used.until) != 1 {
		t.Errorf("%d records", len(used.until))
	}
	if err := two.Consume("a", time.Now().Add(time.Hour)); err == nil {
		t.Error("used twice")
	}
}
