package main

import (
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// The store holds a limited number of sessions of all accounts together. One
// account that signs in again and again must not keep the others out.
func TestOneAccountDoesNotTakeAllSessions(t *testing.T) {
	s := newTestStore(t)
	for _, id := range []string{"busy", "admin"} {
		s.users[id] = &models.User{ID: id, Username: id, Enabled: true}
	}
	now := time.Now()
	signIn := func(user, program, token string, at time.Time) error {
		return s.addSession(models.Session{Token: token, UserID: user, UserAgent: program,
			CreatedAt: at, ExpiresAt: at.Add(sessionLifetime)}, nil)
	}
	if err := signIn("busy", "Firefox", "browser", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for i := range sessionAdmissionMax + 5 {
		if err := signIn("busy", "script", "s"+time.Duration(i).String(), now.Add(time.Duration(i)*time.Millisecond)); err != nil {
			t.Fatalf("sign-in %d: %v", i+1, err)
		}
	}
	if err := signIn("admin", "Firefox", "admin", now); err != nil {
		t.Errorf("somebody else cannot sign in: %v", err)
	}
	if n := len(s.sessions); n != sessionsPerUser+1 {
		t.Errorf("%d sessions, want %d", n, sessionsPerUser+1)
	}
	last := "s" + time.Duration(sessionAdmissionMax+4).String()
	for _, token := range []string{"browser", last} {
		if s.GetSession(token) == nil {
			t.Errorf("session %s was ended", token)
		}
	}
}

func TestOneAccountDoesNotTakeAllTokens(t *testing.T) {
	s := newTestStore(t)
	s.apiTokens = map[string]*models.APIToken{
		"other": {ID: "other", OwnerID: "u2", Kind: "user", Hash: strings.Repeat("ab", 32), Revoked: true},
	}
	mint := func(kind string) (*models.APIToken, error) {
		_, tok, err := s.CreateAPIToken("t", "u1", kind, time.Now().Add(time.Hour), nil)
		return tok, err
	}
	var first *models.APIToken
	for i := range userTokensPerOwner {
		tok, err := mint("user")
		if err != nil {
			t.Fatalf("token %d: %v", i+1, err)
		}
		if first == nil {
			first = tok
		}
	}
	if _, err := mint("user"); err == nil || !strings.Contains(err.Error(), "revoke some") {
		t.Errorf("one token more: %v", err)
	}
	if _, err := mint("system"); err != nil {
		t.Errorf("a token of a service: %v", err)
	}
	if err := s.RevokeAPIToken(first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mint("user"); err != nil {
		t.Errorf("after revoking one: %v", err)
	}
	if n := len(s.apiTokens); n != userTokensPerOwner+2 || s.apiTokens["other"] == nil {
		t.Errorf("%d tokens, want %d with the other account's", n, userTokensPerOwner+2)
	}
}
