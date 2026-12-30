package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"kvm-center/internal/models"
)

// Who was given which rights, and who was deleted, must be readable in the
// audit log also when the record itself is gone.
func TestAuditNamesRightsAndDeletedRecords(t *testing.T) {
	s := newTestStore(t)
	admin := &models.User{ID: "usr_root", Username: "root", Enabled: true, RoleIDs: []string{"role_admin"}}
	do := func(h http.HandlerFunc, method, path, body string) {
		t.Helper()
		w := httptest.NewRecorder()
		h(w, requestAs(admin, method, path, body))
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
	}
	last := func(action string) map[string]string {
		t.Helper()
		events, _ := s.GetAuditEvents(AuditFilter{Action: action})
		if len(events) == 0 {
			t.Fatalf("no entry %s", action)
		}
		return events[0].Detail
	}
	want := func(action, key, value string) {
		t.Helper()
		if got := last(action)[key]; got != value {
			t.Errorf("%s: %s is %q, want %q", action, key, got, value)
		}
	}

	do(handleGroupsCreate(s), "POST", "/api/groups/new", `{"name":"ops","role_ids":["role_viewer"]}`)
	want(AuditGroupCreate, "roles", "role_viewer")
	g := s.ListGroups()[0].ID
	do(handleGroupUpdate(s), "PATCH", "/api/groups/"+g, `{"role_ids":["role_admin"]}`)
	want(AuditGroupUpdate, "roles", "role_admin")

	do(handleUsersCreate(s), "POST", "/api/users/new", `{"username":"carol","password":"long enough","enabled":true,"role_ids":["role_viewer"]}`)
	want(AuditUserCreate, "roles", "role_viewer")
	u := s.GetUserByUsername("carol").ID
	do(handleUserUpdate(s), "PATCH", "/api/users/"+u, `{"group_ids":["`+g+`"]}`)
	want(AuditUserUpdate, "groups", g)
	do(handleUserUpdate(s), "DELETE", "/api/users/"+u, "")
	want(AuditUserDelete, "username", "carol")
	do(handleGroupUpdate(s), "DELETE", "/api/groups/"+g, "")
	want(AuditGroupDelete, "name", "ops")

	role := &models.Role{Name: "helpers", Permissions: []string{"vm.view"}}
	if err := s.CreateRole(role); err != nil {
		t.Fatal(err)
	}
	do(handleRoleUpdate(s), "DELETE", "/api/roles/"+role.ID, "")
	want(AuditRoleDelete, "name", "helpers")

	p := &models.SnapshotPolicy{Name: "nightly", EveryMinutes: 60}
	if err := s.CreateSnapshotPolicy(p); err != nil {
		t.Fatal(err)
	}
	do(handleSnapshotPolicy(s), "DELETE", "/api/snapshot-policies/"+p.ID, "")
	want(AuditSnapPolicyDelete, "name", "nightly")
}
