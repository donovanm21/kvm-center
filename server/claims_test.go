package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"kvm-center/internal/models"
)

// GitHub sends "email": null for everyone who keeps the address private.
func TestSignInWithoutAnEmailGetsItsOwnAccount(t *testing.T) {
	store := newTestStore(t)
	github := &models.IdentityProvider{ID: "gh", Name: "GitHub", Kind: "github", Enabled: true, UserinfoURL: "https://api.github.com/user"}
	signIn := func(body string) (*models.User, error) {
		var claims map[string]any
		if err := json.Unmarshal([]byte(body), &claims); err != nil {
			t.Fatal(err)
		}
		return federatedLogin(store, httptest.NewRequest("GET", "/", nil), github, claims)
	}
	first, err := signIn(`{"id": 1, "login": "first", "email": null, "name": null}`)
	if err != nil {
		t.Fatal(err)
	}
	second, err := signIn(`{"id": 2, "login": "second", "email": null, "name": null}`)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID {
		t.Fatalf("two people without a public address share the account %q", second.Username)
	}
	if first.Email != "" || second.Email != "" {
		t.Errorf("addresses = %q and %q, want none", first.Email, second.Email)
	}
	for _, body := range []string{`{"id": null}`, `{"id": {}}`, `{"id": []}`} {
		if u, err := signIn(body); err == nil {
			t.Errorf("%s signed in as %q", body, u.Username)
		}
	}
}

func TestAccountsSharedByAMissingAddressAreSplit(t *testing.T) {
	path := t.TempDir() + "/state.json"
	store := NewStore(path)
	add := func(u *models.User) string {
		t.Helper()
		if err := store.CreateUser(u); err != nil {
			t.Fatal(err)
		}
		sess, err := store.CreateSession(u.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return sess.Token
	}
	shared := add(&models.User{ID: "u1", Username: "first", Email: "<nil>", Enabled: true, ExternalIDs: []models.ExternalIdentity{
		{ProviderID: "gh", Subject: "1", Email: "<nil>"}, {ProviderID: "gh", Subject: "2", Email: "<nil>"}, {ProviderID: "sso", Subject: "x", Email: "a@example.test"}}})
	alone := add(&models.User{ID: "u2", Username: "alone", Email: "<nil>", Enabled: true, ExternalIDs: []models.ExternalIdentity{{ProviderID: "other", Subject: "1", Email: "<nil>"}}})
	if err := store.SaveChecked(); err != nil {
		t.Fatal(err)
	}

	store = NewStore(path)
	if store.FindUserByExternalID("gh", "2") != nil {
		t.Error("the second person still gets into the account of the first")
	}
	for _, id := range [][3]string{{"gh", "1", "first"}, {"sso", "x", "first"}, {"other", "1", "alone"}} {
		if u := store.FindUserByExternalID(id[0], id[1]); u == nil || u.Username != id[2] || u.Email != "" {
			t.Errorf("identity %v belongs to %+v", id, u)
		}
	}
	if store.GetSession(shared) != nil {
		t.Error("the sessions of the shared account go on")
	}
	if store.GetSession(alone) == nil {
		t.Error("an account nobody shared was signed out")
	}
}

// Two tabs, or a script, may sign the same new person in at the same time.
func TestFirstSignInsAtTheSameTimeShareOneAccount(t *testing.T) {
	store := newTestStore(t)
	provider := &models.IdentityProvider{ID: "sso", Name: "SSO", Kind: "oidc", Enabled: true}
	const tries = 16
	ids := make(chan string, tries)
	start := make(chan struct{})
	for range tries {
		go func() {
			<-start
			u, err := federatedLogin(store, httptest.NewRequest("GET", "/", nil), provider, map[string]any{"sub": "7", "preferred_username": "ann"})
			if err != nil {
				ids <- err.Error()
				return
			}
			ids <- u.ID
		}()
	}
	close(start)
	seen := map[string]bool{}
	for range tries {
		seen[<-ids] = true
	}
	accounts := 0
	for _, u := range store.ListUsers() {
		if len(u.ExternalIDs) > 0 {
			accounts++
		}
	}
	if len(seen) != 1 || accounts != 1 {
		t.Fatalf("results %v, %d accounts for one person", seen, accounts)
	}
}
