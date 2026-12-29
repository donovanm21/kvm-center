package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/crewjam/saml"

	"kvm-center/internal/models"
)

// auditOf returns the events of an action, the successful ones first. The log
// orders events of the same millisecond by their random ID.
func auditOf(s *Store, action string) []models.AuditEvent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []models.AuditEvent
	for _, ev := range s.audit {
		if ev.Action == action {
			out = append(out, *ev)
		}
	}
	slices.SortStableFunc(out, func(a, b models.AuditEvent) int {
		if a.Success == b.Success {
			return 0
		} else if a.Success {
			return -1
		}
		return 1
	})
	return out
}

func TestSAMLSignInsAreAudited(t *testing.T) {
	f := newSAMLTestIDP(t)
	signIn := func(prepare func(*saml.IdpAuthnRequest)) {
		req := f.authnRequest()
		f.assert(req)
		prepare(req)
		f.post(f.response(req))
	}
	signIn(func(*saml.IdpAuthnRequest) {})
	signIn(func(*saml.IdpAuthnRequest) {})
	signIn(func(req *saml.IdpAuthnRequest) {
		req.Assertion.Conditions.AudienceRestrictions[0].Audience.Value = strings.Repeat("x", 5000)
	})
	logins := auditOf(f.store, AuditLogin)
	if len(logins) != 3 {
		t.Fatalf("%d sign-ins recorded, want 3: %+v", len(logins), logins)
	}
	for i, ev := range logins {
		if ev.Detail["via"] != "saml" || ev.Detail["provider"] != "Test SSO" || ev.ActorIP == "" {
			t.Errorf("event %d: %+v", i, ev)
		}
		if want := i < 2; ev.Success != want || (ev.ActorName == "bob") != want || (ev.Error == "") != want || len(ev.Error) > 310 {
			t.Errorf("event %d: success %v, actor %q, error of %d bytes", i, ev.Success, ev.ActorName, len(ev.Error))
		}
	}
	if created := auditOf(f.store, AuditUserCreate); len(created) != 1 || created[0].ActorName != "bob" || created[0].Detail["provider"] != "Test SSO" {
		t.Errorf("new account: %+v", created)
	}
}

func TestOIDCSignInsAreAudited(t *testing.T) {
	s := newTestStore(t)
	p := &models.IdentityProvider{Kind: "oidc"}
	oidcSignIn(t, s, p, map[string]any{"sub": "b", "preferred_username": "bob"})
	oidcSignIn(t, s, p, map[string]any{"preferred_username": "nobody"})
	got := auditOf(s, AuditLogin)
	if len(got) != 2 || !got[0].Success || got[0].ActorName != "bob" || got[0].Detail["via"] != "oidc" ||
		got[1].Success || !strings.Contains(got[1].Error, "subject") || got[1].Detail["provider"] != "SSO" {
		t.Errorf("%+v", got)
	}
}

func TestLinkingAnAccountIsAudited(t *testing.T) {
	s := newTestStore(t)
	s.users["u1"].Email = "alice@example.test"
	p := &models.IdentityProvider{ID: "p", Name: "Directory", Kind: "ldap"}
	r := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	if _, err := federatedLogin(s, r, p, map[string]any{"sub": "a", "email": "alice@example.test"}); err != nil {
		t.Fatal(err)
	}
	if got := auditOf(s, AuditUserUpdate); len(got) != 1 || got[0].Resource != "user/u1" || got[0].Detail["linked_provider"] != "Directory" {
		t.Errorf("%+v", got)
	}
}

func TestFirstAdministratorIsAudited(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	t.Cleanup(func() { s.saveWG.Wait() })
	w := httptest.NewRecorder()
	handleAuthRegister(s)(w, httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(`{"username":"first","password":"long-enough"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := auditOf(s, AuditUserCreate); len(got) != 1 || got[0].ActorName != "first" {
		t.Errorf("%+v", got)
	}
}
