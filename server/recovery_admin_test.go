package main

import (
	"testing"

	"kvm-center/internal/models"
)

func TestRecoverAdmin(t *testing.T) {
	path := t.TempDir() + "/data.json"
	s := NewStore(path)
	check := func(password string) *models.User {
		t.Helper()
		u := NewStore(path).GetUserByUsername("ADMIN") // as the next start finds it
		if u == nil || !verifyPassword(password, u.PasswordHash) {
			t.Fatalf("no admin with the new password: %+v", u)
		}
		if !u.Enabled || u.TOTPEnabled || u.TOTPSecret != "" || !hasPermission(s, u, models.PermAdmin) {
			t.Errorf("the account cannot be used: %+v", u)
		}
		return u
	}
	first, err := recoverAdmin(s)
	if err != nil {
		t.Fatal(err)
	}
	u := check(first)

	// Somebody lost everything about the existing account.
	if err := s.UpdateUser(u.ID, func(u *models.User) error {
		u.Email, u.Enabled, u.TOTPEnabled, u.TOTPSecret, u.RoleIDs = "a@test", false, true, "ABC", []string{"role_viewer"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sess, err := s.CreateSession(u.ID, "old browser")
	if err != nil {
		t.Fatal(err)
	}
	other := &models.User{Username: "eve", Enabled: true, PasswordHash: "x"}
	if err := s.CreateUser(other); err != nil {
		t.Fatal(err)
	}
	second, err := recoverAdmin(s)
	if err != nil {
		t.Fatal(err)
	}
	if again := check(second); second == first || again.ID != u.ID || again.Email != "a@test" || len(again.RoleIDs) != 2 {
		t.Errorf("not the same account with a new password: %+v", again)
	}
	if s.GetSession(sess.Token) != nil {
		t.Error("an old session still works")
	}
	if len(s.ListUsers()) != 2 || s.GetUserByID(other.ID).PasswordHash != "x" {
		t.Error("another account was changed")
	}
}
