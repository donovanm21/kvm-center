package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

const (
	idpTestSecret   = "synthetic-client-secret"
	idpTestPassword = "synthetic-bind-password"
)

func useTestSecretKey(t *testing.T) {
	t.Helper()
	previous := secretBoxKey
	t.Cleanup(func() { secretBoxKey = previous })
	if err := loadSecretBox(""); err != nil {
		t.Fatal(err)
	}
}

func sendIDP(t *testing.T, h http.Handler, path, body string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
}

// savedState returns what the store writes to disk.
func savedState(t *testing.T, s *Store) string {
	t.Helper()
	s.saveWG.Wait()
	if err := s.SaveChecked(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.dataFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tokenRequestSecret runs the code exchange and returns the client secret the
// identity provider receives.
func tokenRequestSecret(t *testing.T, p *models.IdentityProvider) string {
	t.Helper()
	var got string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.FormValue("client_secret")
		_, _ = w.Write([]byte(`{"access_token":"synthetic"}`))
	}))
	defer idp.Close()
	if _, err := exchangeCode(p, idp.URL, "code", "https://kvm.example.test/cb"); err != nil {
		t.Fatal(err)
	}
	return got
}

func bindPassword(t *testing.T, p *models.IdentityProvider) string {
	t.Helper()
	got, err := DecryptSecret(p.LDAP.BindPassword)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestIDPSecretsAreEncryptedAtRest(t *testing.T) {
	useTestSecretKey(t)
	s := newTestStore(t)
	sendIDP(t, handleIDPsCreate(s), "/api/idps/new", `{"id":"oidc1","kind":"oidc","name":"SSO","client_id":"c","client_secret":"`+idpTestSecret+`"}`)
	sendIDP(t, handleIDPsCreate(s), "/api/idps/new", `{"id":"ldap1","kind":"ldap","name":"Directory","ldap":{"bind_dn":"cn=svc","bind_password":"`+idpTestPassword+`"}}`)

	check := func(step, secret, password string) {
		t.Helper()
		state := savedState(t, s)
		if !strings.Contains(state, `"oidc1"`) || !strings.Contains(state, `"ldap1"`) {
			t.Fatalf("%s: providers missing from the saved state", step)
		}
		if strings.Contains(state, secret) || strings.Contains(state, password) {
			t.Errorf("%s: a secret was saved in plain text", step)
		}
		if got := tokenRequestSecret(t, s.GetIDP("oidc1")); got != secret {
			t.Errorf("%s: identity provider received client secret %q, want %q", step, got, secret)
		}
		if got := bindPassword(t, s.GetIDP("ldap1")); got != password {
			t.Errorf("%s: bind password %q, want %q", step, got, password)
		}
	}
	check("create", idpTestSecret, idpTestPassword)

	// The form sends an empty secret to keep the current one.
	sendIDP(t, handleIDPUpdate(s), "/api/idps/oidc1", `{"name":"SSO 2","client_secret":""}`)
	sendIDP(t, handleIDPUpdate(s), "/api/idps/ldap1", `{"ldap":{"bind_dn":"cn=other","bind_password":""}}`)
	check("edit keeping the secrets", idpTestSecret, idpTestPassword)
	if got := s.GetIDP("ldap1").LDAP.BindDN; got != "cn=other" {
		t.Errorf("bind DN %q was not updated", got)
	}

	sendIDP(t, handleIDPUpdate(s), "/api/idps/oidc1", `{"client_secret":"rotated-client-secret"}`)
	sendIDP(t, handleIDPUpdate(s), "/api/idps/ldap1", `{"ldap":{"bind_dn":"cn=svc","bind_password":"rotated-bind-password"}}`)
	check("edit replacing the secrets", "rotated-client-secret", "rotated-bind-password")
}

func TestStoredPlaintextIDPSecretsAreSealed(t *testing.T) {
	useTestSecretKey(t)
	s := newTestStore(t)
	s.idps["old"] = &models.IdentityProvider{ID: "old", Kind: "oidc", Name: "Old", ClientID: "c", ClientSecret: idpTestSecret}
	s.idps["dir"] = &models.IdentityProvider{ID: "dir", Kind: "ldap", Name: "Dir", LDAP: &models.LDAPConfig{BindPassword: idpTestPassword}}
	s.idps["saml"] = &models.IdentityProvider{ID: "saml", Kind: "saml", Name: "No secret"}

	if n, err := s.SealStoredIDPSecrets(); err != nil || n != 2 {
		t.Fatalf("sealed %d, %v; want 2 providers", n, err)
	}
	if state := savedState(t, s); strings.Contains(state, idpTestSecret) || strings.Contains(state, idpTestPassword) {
		t.Error("a secret is still saved in plain text")
	}
	if got := tokenRequestSecret(t, s.GetIDP("old")); got != idpTestSecret {
		t.Errorf("client secret %q after sealing", got)
	}
	if got := bindPassword(t, s.GetIDP("dir")); got != idpTestPassword {
		t.Errorf("bind password %q after sealing", got)
	}
	if n, err := s.SealStoredIDPSecrets(); err != nil || n != 0 {
		t.Errorf("second start sealed %d, %v; want nothing to do", n, err)
	}
}

func TestFailedIDPUpdateChangesNothing(t *testing.T) {
	useTestSecretKey(t)
	s := newTestStore(t)
	sendIDP(t, handleIDPsCreate(s), "/api/idps/new", `{"id":"ldap1","kind":"ldap","name":"Directory","ldap":{"bind_dn":"cn=svc","bind_password":"`+idpTestPassword+`"}}`)
	held := s.GetIDP("ldap1")
	key := secretBoxKey
	secretBoxKey = nil // encryption is impossible

	w := httptest.NewRecorder()
	handleIDPUpdate(s).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/idps/ldap1",
		strings.NewReader(`{"name":"Changed","ldap":{"bind_dn":"cn=other","bind_password":"new"}}`)))
	secretBoxKey = key
	if w.Code == http.StatusOK {
		t.Fatal("update accepted without encryption")
	}
	if p := s.GetIDP("ldap1"); p.Name != "Directory" || p.LDAP.BindDN != "cn=svc" || bindPassword(t, p) != idpTestPassword {
		t.Errorf("a refused update changed the provider: %q %q", p.Name, p.LDAP.BindDN)
	}

	sendIDP(t, handleIDPUpdate(s), "/api/idps/ldap1", `{"ldap":{"bind_dn":"cn=other"}}`)
	if held.LDAP.BindDN != "cn=svc" {
		t.Error("an update changed a provider that a reader already holds")
	}
}

func TestIDPEditThatCannotWorkIsRefused(t *testing.T) {
	useTestSecretKey(t)
	s := newTestStore(t)
	sendIDP(t, handleIDPsCreate(s), "/api/idps/new", `{"id":"oidc1","kind":"oidc","name":"SSO","issuer":"https://a.test","client_id":"c","client_secret":"`+idpTestSecret+`"}`)
	sendIDP(t, handleIDPsCreate(s), "/api/idps/new", `{"id":"ldap1","kind":"ldap","name":"Directory","ldap":{"url":"ldaps://a.test","bind_dn":"cn=svc","bind_password":"`+idpTestPassword+`"}}`)
	s.mu.Lock() // a save may still run
	s.idps["old"] = &models.IdentityProvider{ID: "old", Kind: "oidc", Name: "Incomplete", Enabled: true}
	s.mu.Unlock()

	for _, tc := range []struct{ id, body, want string }{
		{"oidc1", `{"name":" "}`, "name required"},
		{"oidc1", `{"client_id":""}`, "client_id required"},
		{"ldap1", `{"kind":"oidc"}`, "client_id required"},
		{"oidc1", `{"issuer":"https://b.test","client_secret":""}`, "client secret again"},
		{"oidc1", `{"token_url":"https://b.test/token"}`, "client secret again"},
		{"oidc1", `{"kind":"google"}`, "client secret again"},
		{"ldap1", `{"ldap":{"url":"ldap://b.test","bind_dn":"cn=svc"}}`, "bind password again"},
		{"oidc1", `{"issuer":"https://b.test","client_secret":"` + idpTestSecret + `"}`, ""},
		{"ldap1", `{"ldap":{"url":"ldap://b.test","bind_dn":"cn=svc","bind_password":"` + idpTestPassword + `"}}`, ""},
		{"old", `{"enabled":false}`, ""}, // incomplete before: can still be turned off
	} {
		w := httptest.NewRecorder()
		handleIDPUpdate(s).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/idps/"+tc.id, strings.NewReader(tc.body)))
		if tc.want == "" {
			if w.Code != http.StatusOK {
				t.Errorf("%s %s: %d %s", tc.id, tc.body, w.Code, w.Body)
			}
			continue
		}
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s %s: %d %s, want %q", tc.id, tc.body, w.Code, w.Body, tc.want)
		}
		if p := s.GetIDP(tc.id); p.Name == " " || p.Issuer == "https://b.test" {
			t.Errorf("%s %s: refused, but the provider changed", tc.id, tc.body)
		}
	}
}
