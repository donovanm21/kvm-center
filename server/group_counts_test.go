package main

import (
	"testing"

	"kvm-center/internal/models"
)

func TestGroupMemberCountsDistinctUsers(t *testing.T) {
	s := newTestStore(t)
	for _, id := range []string{"ops", "dev"} {
		if err := s.CreateGroup(&models.Group{ID: id, Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []*models.User{
		{Username: "count-first", GroupIDs: []string{"ops", "dev", "ops"}},
		{Username: "count-second", GroupIDs: []string{"ops"}},
	} {
		if err := s.CreateUser(u); err != nil {
			t.Fatal(err)
		}
	}
	counts := s.GroupMemberCounts()
	for _, id := range []string{"ops", "dev"} {
		if want := len(s.GroupMembers(id)); counts[id] != want {
			t.Errorf("%s count = %d, member list has %d users", id, counts[id], want)
		}
	}
}
