package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// After a host has failed its last report stays, so a VM that was started on
// another host is listed twice.
func TestVMIsFoundOnTheHostThatStillReports(t *testing.T) {
	const vm = "11111111-1111-4111-8111-111111111111"
	for range 20 { // the order of a map differs from one time to the next
		s := newTestStore(t)
		s.hosts["a"] = &models.Host{ID: "a", LastSeen: time.Now().Add(-time.Hour)}
		s.hosts["b"] = &models.Host{ID: "b", LastSeen: time.Now()}
		s.hosts["c"] = &models.Host{ID: "c", LastSeen: time.Now()}
		s.vms["a"] = []*models.VM{{UUID: vm, HostID: "a", State: models.VMRunning}}
		s.vms["b"] = []*models.VM{{UUID: vm, HostID: "b", State: models.VMStopped}}
		s.vms["c"] = []*models.VM{{UUID: strings.ToUpper(vm), HostID: "c", State: models.VMRunning}}
		if v := s.GetVMByUUID(vm); v == nil || v.HostID != "c" {
			t.Fatalf("GetVMByUUID: %+v", v)
		}
		if v, h := s.lookupVMByUUID(vm); v == nil || h.ID != "c" {
			t.Fatalf("lookupVMByUUID: %+v on %+v", v, h)
		}
		var hosts []string // clients take the first entry of the list
		for _, v := range s.GetVMs("") {
			hosts = append(hosts, v.HostID)
		}
		if !slices.Equal(hosts, []string{"c", "b", "a"}) {
			t.Fatalf("GetVMs lists the hosts %v", hosts)
		}
	}
}

func TestEditOfASnapshotPolicyIsChecked(t *testing.T) {
	s := newTestStore(t)
	policy := &models.SnapshotPolicy{Name: "nightly", Enabled: true, EveryMinutes: 60, RetentionKeep: 7}
	if err := s.CreateSnapshotPolicy(policy); err != nil {
		t.Fatal(err)
	}
	put := func(body string) int {
		w := httptest.NewRecorder()
		handleSnapshotPolicy(s)(w, httptest.NewRequest(http.MethodPut, "/api/snapshot-policies/"+policy.ID, strings.NewReader(body)))
		return w.Code
	}
	for _, body := range []string{`{"every_minutes":0}`, `{"every_minutes":-5}`, `{"name":""}`, `{"retention_keep":-1}`} {
		if code := put(body); code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, code)
		}
	}
	if p := s.GetSnapshotPolicy(policy.ID); p.Name != "nightly" || p.EveryMinutes != 60 || p.RetentionKeep != 7 {
		t.Errorf("a refused edit changed the policy: %+v", p)
	}
	if code := put(`{"every_minutes":30}`); code != http.StatusOK || s.GetSnapshotPolicy(policy.ID).EveryMinutes != 30 {
		t.Errorf("a valid edit: %d", code)
	}
}

func TestRemovalLeavesCopiesAlone(t *testing.T) {
	s := newTestStore(t)
	s.groups["g1"], s.groups["g2"] = &models.Group{ID: "g1", Name: "one", RoleIDs: []string{"r1", "r2"}}, &models.Group{ID: "g2", Name: "two"}
	s.roles["r1"] = &models.Role{ID: "r1"}
	s.users["u1"].GroupIDs, s.users["u1"].RoleIDs = []string{"g1", "g2"}, []string{"r1", "r2"}
	user, group := s.GetUserByID("u1"), s.ListGroups()[0]
	if _, _, err := s.SetGroupMembers("g1", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRole("r1"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(user.GroupIDs, []string{"g1", "g2"}) || !slices.Equal(user.RoleIDs, []string{"r1", "r2"}) || !slices.Equal(group.RoleIDs, []string{"r1", "r2"}) {
		t.Errorf("copies changed: %v %v %v", user.GroupIDs, user.RoleIDs, group.RoleIDs)
	}
	if now := s.GetUserByID("u1"); !slices.Equal(now.GroupIDs, []string{"g2"}) || !slices.Equal(now.RoleIDs, []string{"r2"}) {
		t.Errorf("not removed: %v %v", now.GroupIDs, now.RoleIDs)
	}
	policy := &models.SnapshotPolicy{Name: "nightly", EveryMinutes: 60}
	if err := s.CreateSnapshotPolicy(policy); err != nil {
		t.Fatal(err)
	}
	listed := s.ListSnapshotPolicies()[0]
	s.runOneSnapshotPolicy(t.Context(), s.GetSnapshotPolicy(policy.ID), time.Now())
	if !listed.LastRunAt.IsZero() || !policy.LastRunAt.IsZero() {
		t.Error("a run changed a policy that was handed out before")
	}
}
