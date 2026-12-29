package main

import (
	"testing"
	"time"

	ldap "github.com/go-ldap/ldap/v3"

	"kvm-center/internal/models"
)

func TestLDAPFilterTakesTheNameInEveryPlace(t *testing.T) {
	for filter, want := range map[string]string{
		"(uid=%s)":                             `(uid=a%s\2a)`,
		"(|(uid=%s)(mail=%s))":                 `(|(uid=a%s\2a)(mail=a%s\2a))`,
		"(|(uid={username})(mail={username}))": `(|(uid=a%s\2a)(mail=a%s\2a))`,
		"(&(objectClass=person)(cn=%s))":       `(&(objectClass=person)(cn=a%s\2a))`,
	} {
		got := ldapFilter(filter, "a%s*")
		if got != want {
			t.Errorf("%s became %s, want %s", filter, got, want)
		}
		if _, err := ldap.CompileFilter(got); err != nil {
			t.Errorf("%s: %v", got, err)
		}
	}
}

// Active Directory's ID is no text. The account must still be found after the
// server saved and loaded it, also when an earlier version saved the bytes.
func TestDirectoryAccountIsFoundAfterARestart(t *testing.T) {
	raw := "\x8f\x01\xfeA\x00\xc3(\xa0\x9d\"\\z\xff\xf0\x9f\x92"
	const guid = "8f01fe4100c328a09d225c7afff09f92"
	path := t.TempDir() + "/state.json"
	store := NewStore(path)
	for i, name := range []string{"alice_2", "alice", "alice_3"} { // the oldest is alice
		if err := store.CreateUser(&models.User{Username: name, Enabled: true, CreatedAt: time.Unix(int64(100+(i-1)*(i-1)), 0),
			ExternalIDs: []models.ExternalIdentity{{ProviderID: "ad", Subject: raw}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveChecked(); err != nil {
		t.Fatal(err)
	}
	store = NewStore(path)
	if store.FindUserByExternalID("ad", raw) != nil {
		t.Fatal("the bytes were saved as they are; this test proves nothing")
	}
	store.adoptRawGUID("other", raw, guid)
	if store.FindUserByExternalID("other", guid) != nil {
		t.Error("an account of another directory was taken")
	}
	store.adoptRawGUID("ad", raw, guid)
	if err := store.SaveChecked(); err != nil {
		t.Fatal(err)
	}
	store = NewStore(path)
	if u := store.FindUserByExternalID("ad", guid); u == nil || u.Username != "alice" {
		t.Fatalf("found %+v, want the oldest account", u)
	}
	store.adoptRawGUID("ad", raw, guid) // the next sign-in
	n := 0
	for _, u := range store.ListUsers() {
		for _, ext := range u.ExternalIDs {
			if ext.Subject == guid {
				n++
			}
		}
	}
	if n != 1 {
		t.Errorf("%d accounts have the directory's ID, want 1", n)
	}
}
