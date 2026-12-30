package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

const (
	localEmail     = "alice@example.test"
	githubUserinfo = "https://api.github.com/user"
)

// oidcSignIn runs the real callback against a provider that returns claims,
// and returns the user the session belongs to, or nil and the error shown.
func oidcSignIn(t *testing.T, s *Store, p *models.IdentityProvider, claims map[string]any) (*models.User, string) {
	t.Helper()
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Write([]byte(`{"access_token":"synthetic"}`))
			return
		}
		json.NewEncoder(w).Encode(claims)
	}))
	defer idp.Close()
	s.saveWG.Wait() // p can be in the store, which may still be saving
	p.Enabled, p.ClientID = true, "synthetic"
	p.AuthURL, p.TokenURL, p.UserinfoURL = idp.URL+"/auth", idp.URL+"/token", idp.URL+"/userinfo"
	if p.ID == "" {
		p.Name = "SSO"
		if err := s.CreateIDP(p); err != nil {
			t.Fatal(err)
		}
	} else { // the store has its own copy, with the address of the previous server
		stored := *p
		s.mu.Lock()
		s.idps[p.ID] = &stored
		s.mu.Unlock()
	}
	r := httptest.NewRequest(http.MethodGet, "https://kvm.example.test/api/auth/oidc/callback?code=c&state=st", nil)
	r.AddCookie(&http.Cookie{Name: oidcStateCookie, Value: "st|" + p.ID})
	w := httptest.NewRecorder()
	handleOIDCCallback(s)(w, r)
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	token := samlSessionCookie(w)
	if token == "" {
		return nil, loc.Query().Get("oidc_error")
	}
	users := s.ListUsers()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range users {
		for _, sess := range s.sessions {
			if sess.UserID == u.ID {
				return u, ""
			}
		}
	}
	t.Fatal("session without a user")
	return nil, ""
}

func storeWithLocalAccount(t *testing.T, enabled bool) *Store {
	t.Helper()
	s := newTestStore(t)
	s.mu.Lock()
	s.users["u1"].Email, s.users["u1"].Enabled = localEmail, enabled
	s.mu.Unlock()
	return s
}

func TestFederatedLoginLinksOnlyConfirmedEmail(t *testing.T) {
	for name, tc := range map[string]struct {
		provider models.IdentityProvider
		claims   map[string]any
		linked   bool
	}{
		"verified":                 {models.IdentityProvider{Kind: "oidc"}, map[string]any{"email_verified": true}, true},
		"verified, sent as text":   {models.IdentityProvider{Kind: "oidc"}, map[string]any{"email_verified": "true"}, true},
		"not verified":             {models.IdentityProvider{Kind: "oidc"}, map[string]any{"email_verified": false}, false},
		"not said":                 {models.IdentityProvider{Kind: "microsoft"}, nil, false},
		"google, not verified":     {models.IdentityProvider{Kind: "google"}, map[string]any{"email_verified": false}, false},
		"not said, operator trust": {models.IdentityProvider{Kind: "microsoft", TrustEmail: true}, nil, true},
		"another claim":            {models.IdentityProvider{Kind: "oidc", EmailClaim: "upn"}, map[string]any{"upn": localEmail, "email_verified": true}, false},
		"other GitHub server":      {models.IdentityProvider{Kind: "github", SubjectClaim: "sub"}, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := storeWithLocalAccount(t, true)
			claims := map[string]any{"sub": "ext-1", "email": strings.ToUpper(localEmail)}
			for k, v := range tc.claims {
				claims[k] = v
			}
			u, msg := oidcSignIn(t, s, &tc.provider, claims)
			if tc.linked {
				if u == nil || u.ID != "u1" {
					t.Fatalf("signed in as %+v (%s), want the local account", u, msg)
				}
				return
			}
			if u != nil {
				t.Fatalf("signed in as %q with an unconfirmed address", u.Username)
			}
			if !strings.Contains(msg, "did not confirm") {
				t.Errorf("message %q does not explain the refusal", msg)
			}
			if len(s.GetUserByID("u1").ExternalIDs) != 0 || len(s.ListUsers()) != 1 {
				t.Error("a refused sign-in changed the accounts")
			}
		})
	}
}

func TestEmailTrustByKind(t *testing.T) {
	for _, tc := range []struct {
		p    models.IdentityProvider
		want bool
	}{
		{models.IdentityProvider{Kind: "ldap"}, true},
		{models.IdentityProvider{Kind: "saml"}, true},
		{models.IdentityProvider{Kind: "github", UserinfoURL: githubUserinfo}, true},
		{models.IdentityProvider{Kind: "github", UserinfoURL: "https://github.example.test/api/v3/user"}, false},
		{models.IdentityProvider{Kind: "oidc"}, false},
	} {
		if got := emailIsTrusted(&tc.p, map[string]any{"email": localEmail}); got != tc.want {
			t.Errorf("%s %s: trusted = %v, want %v", tc.p.Kind, tc.p.UserinfoURL, got, tc.want)
		}
	}
}

// Without a local account to protect, the sign-in works, but the unconfirmed
// address must not attract a later sign-in by its real owner.
func TestFederatedLoginDoesNotClaimUnconfirmedEmail(t *testing.T) {
	s := newTestStore(t)
	first, msg := oidcSignIn(t, s, &models.IdentityProvider{Kind: "microsoft"}, map[string]any{"sub": "ext-1", "email": localEmail, "preferred_username": "mallory"})
	if first == nil {
		t.Fatalf("refused: %s", msg)
	}
	if first.Email != "" || first.ExternalIDs[0].Email != localEmail {
		t.Errorf("account email %q, linked identity email %q", first.Email, first.ExternalIDs[0].Email)
	}
	s.mu.Lock() // a background save may be reading them
	clear(s.sessions)
	s.mu.Unlock()
	second, msg := oidcSignIn(t, s, &models.IdentityProvider{Kind: "oidc"}, map[string]any{"sub": "ext-2", "email": localEmail, "email_verified": true, "preferred_username": "alice.b"})
	if second == nil || second.ID == first.ID {
		t.Fatalf("owner signed in as %+v (%s)", second, msg)
	}
	if second.Email != localEmail {
		t.Errorf("confirmed address not stored: %q", second.Email)
	}
}

func TestFederatedLoginDoesNotReplaceDisabledAccount(t *testing.T) {
	s := storeWithLocalAccount(t, false)
	u, msg := oidcSignIn(t, s, &models.IdentityProvider{Kind: "oidc"}, map[string]any{"sub": "ext-1", "email": localEmail, "email_verified": true})
	if u != nil || !strings.Contains(msg, "disabled") || len(s.ListUsers()) != 1 {
		t.Fatalf("signed in as %+v, message %q, %d accounts", u, msg, len(s.ListUsers()))
	}
}

func TestIDPUpdateSetsTrustEmail(t *testing.T) {
	s := newTestStore(t)
	p := &models.IdentityProvider{Kind: "microsoft", Name: "SSO", ClientID: "c"}
	if err := s.CreateIDP(p); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		body, _ := json.Marshal(map[string]bool{"trust_email": want})
		w := httptest.NewRecorder()
		handleIDPUpdate(s).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/idps/"+p.ID, strings.NewReader(string(body))))
		if w.Code != http.StatusOK || s.GetIDP(p.ID).TrustEmail != want {
			t.Fatalf("trust_email=%v: status %d, stored %v", want, w.Code, s.GetIDP(p.ID).TrustEmail)
		}
	}
}

func TestLargeNumericSubjectsStayApart(t *testing.T) {
	s := newTestStore(t)
	p := &models.IdentityProvider{Kind: "oidc", SubjectClaim: "id"}
	signIn := func(id int64) *models.User {
		t.Helper()
		u, reason := oidcSignIn(t, s, p, map[string]any{"id": id, "preferred_username": "someone"})
		if u == nil {
			t.Fatal(reason)
		}
		s.mu.Lock()
		clear(s.sessions) // oidcSignIn looks for the user by the session
		s.mu.Unlock()
		return u
	}
	first, second := signIn(1234567890123456768), signIn(1234567890123456789)
	if first.ID == second.ID {
		t.Error("one account for two IDs")
	}
	if again := signIn(1234567890123456789); again.ID != second.ID || again.ExternalIDs[0].Subject != "1234567890123456789" {
		t.Errorf("%+v, want the account %s", again, second.ID)
	}
	if small := signIn(583231); small.ExternalIDs[0].Subject != "583231" {
		t.Errorf("%+v", small.ExternalIDs)
	}
}
