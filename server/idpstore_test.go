package main

import (
	"testing"

	"kvm-center/internal/models"
)

// Copies of a user are read without the lock, also when the user signs in again.
func TestLinkingAnIdentityAgainLeavesCopiesAlone(t *testing.T) {
	s := NewStoreWithBackend(nil, t.TempDir()+"/state.json")
	u := &models.User{ID: "u1", Username: "ann", Enabled: true}
	if err := s.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	link := func(email string) *models.User {
		t.Helper()
		if err := s.LinkExternalIdentity(u.ID, models.ExternalIdentity{ProviderID: "p", Subject: "s", Email: email}); err != nil {
			t.Fatal(err)
		}
		return s.GetUserByID(u.ID)
	}
	before, after := link("old@example.org"), link("new@example.org")
	if before.ExternalIDs[0].Email != "old@example.org" || after.ExternalIDs[0].Email != "new@example.org" || len(after.ExternalIDs) != 1 {
		t.Errorf("before %+v, after %+v", before.ExternalIDs, after.ExternalIDs)
	}
}

// The handlers go on reading what they have just stored, without the lock.
func TestStoredRecordsAreNotTheCallers(t *testing.T) {
	s := NewStoreWithBackend(nil, t.TempDir()+"/state.json")
	u := &models.User{Username: "ann"}
	g := &models.Group{Name: "ops"}
	r := &models.Role{Name: "ops"}
	p := &models.IdentityProvider{Name: "sso", Kind: "oidc", ClientID: "c"}
	sc := &models.BackupSchedule{EveryHours: 24}
	for _, err := range []error{s.CreateUser(u), s.CreateGroup(g), s.CreateRole(r), s.CreateIDP(p)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	s.SetBackupSchedule(sc)
	if s.users[u.ID] == u || s.groups[g.ID] == g || s.roles[r.ID] == r || s.idps[p.ID] == p || s.backupSchedule == sc {
		t.Error("the store keeps a record of its caller")
	}
}
