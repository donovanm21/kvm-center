package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// A script copies a role by reading it, changing the name and posting it. The
// ID in what it read must not make the copy replace the original.
func TestCopiedRoleOrGroupIsNew(t *testing.T) {
	s := newTestStore(t)
	s.ensureBuiltInRoles()
	admin := *s.roles["role_admin"]
	group := &models.Group{Name: "admins", RoleIDs: []string{"role_admin"}}
	if err := s.CreateGroup(group); err != nil {
		t.Fatal(err)
	}
	post := func(h http.HandlerFunc, record any) (*httptest.ResponseRecorder, string) {
		body, _ := json.Marshal(record)
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body))))
		var created struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &created)
		return w, created.ID
	}

	role := admin
	role.Name, role.Permissions = "Watcher", []string{models.PermVMView}
	if w, id := post(handleRolesCreate(s), role); w.Code != http.StatusOK || id == "" || id == admin.ID {
		t.Errorf("copy of a role: %d %s", w.Code, w.Body)
	}
	if got := s.roles[admin.ID]; got.Name != admin.Name || !got.BuiltIn || !slices.Equal(got.Permissions, admin.Permissions) {
		t.Errorf("the original role became %+v", got)
	}

	copied := *group
	copied.Name, copied.RoleIDs = "watchers", nil
	if w, id := post(handleGroupsCreate(s), copied); w.Code != http.StatusOK || id == "" || id == group.ID {
		t.Errorf("copy of a group: %d %s", w.Code, w.Body)
	}
	if got := s.groups[group.ID]; got.Name != "admins" || !slices.Equal(got.RoleIDs, []string{"role_admin"}) {
		t.Errorf("the original group became %+v", got)
	}
}

// A new name has to meet the same conditions as the name of a new role or group.
func TestRenamedRoleOrGroupKeepsNamesUnique(t *testing.T) {
	s := newTestStore(t)
	for _, name := range []string{"one", "two"} {
		if err := s.CreateRole(&models.Role{ID: "role-" + name, Name: name}); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateGroup(&models.Group{ID: "group-" + name, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	rename := func(kind, to string) int {
		h, path := handleRoleUpdate(s), "/api/roles/role-one"
		if kind == "group" {
			h, path = handleGroupUpdate(s), "/api/groups/group-one"
		}
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"name":"`+to+`","description":"changed"}`)))
		return w.Code
	}
	for _, kind := range []string{"role", "group"} {
		for _, name := range []string{"", "TWO"} {
			if code := rename(kind, name); code != http.StatusBadRequest {
				t.Errorf("%s renamed to %q: %d", kind, name, code)
			}
		}
	}
	if r, g := s.roles["role-one"], s.groups["group-one"]; r.Name != "one" || r.Description != "" || g.Name != "one" || g.Description != "" {
		t.Errorf("a refused change was made: %+v %+v", r, g)
	}
	for _, kind := range []string{"role", "group"} {
		if code := rename(kind, "One"); code != http.StatusOK {
			t.Errorf("%s: another spelling of its own name: %d", kind, code)
		}
	}
}
