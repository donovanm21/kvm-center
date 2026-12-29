package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"kvm-center/internal/models"
)

var inventoryRoutes = []struct{ method, path, perm string }{
	{"GET", "/api/hosts", "host.view"},
	{"GET", "/api/hosts/hv01", "host.view"},
	{"GET", "/api/hosts/hv01/metrics", "host.view"},
	{"GET", "/api/vms", "vm.view"},
	{"GET", "/api/vms/11111111-1111-4111-8111-111111111111", "vm.view"},
	{"GET", "/api/vms/snapshots?host=hv01&vm=web", "vm.view"},
	{"GET", "/api/vms/screenshot?host=hv01&vm=web", "vm.console"},
	{"GET", "/api/storage", "storage.view"},
	{"GET", "/api/migrations", "vm.view"},
	{"GET", "/api/migrate-status?host=hv01", "vm.view"},
	{"POST", "/api/migrations/record", "vm.migrate"},
}

// Accounts created by single sign-on have no role, and a token can be limited
// to other scopes, so being signed in must not be enough to read the fleet.
func TestInventoryRoutesNeedPermission(t *testing.T) {
	s := newTestStore(t)
	// Background saves read the store, so change it only under its lock.
	s.mu.Lock()
	s.roles["custom"] = &models.Role{ID: "custom", Name: "Custom"}
	s.users["u1"].RoleIDs = []string{"custom"}
	s.users["admin"] = &models.User{ID: "admin", Username: "admin", Enabled: true, RoleIDs: []string{"role_admin"}}
	s.mu.Unlock()
	allow := func(perms ...string) {
		s.mu.Lock()
		s.roles["custom"].Permissions = perms
		s.mu.Unlock()
	}
	mux := http.NewServeMux()
	registerInventoryRoutes(mux, s)
	h := authMiddleware(s, mux)

	token := func(user string, scopes ...string) string {
		t.Helper()
		full, _, err := s.CreateAPIToken("t", user, "user", time.Time{}, scopes)
		if err != nil {
			t.Fatal(err)
		}
		return full
	}
	status := func(method, path, bearer string) int {
		r := httptest.NewRequest(method, path, nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	plain, elsewhere := token("u1"), token("admin", "audit.view")
	for _, route := range inventoryRoutes {
		if got := status(route.method, route.path, ""); got != http.StatusUnauthorized {
			t.Errorf("%s without a session: %d, want 401", route.path, got)
		}
		allow()
		if got := status(route.method, route.path, plain); got != http.StatusForbidden {
			t.Errorf("%s without a permission: %d, want 403", route.path, got)
		}
		allow(route.perm)
		if got := status(route.method, route.path, plain); got == http.StatusForbidden || got == http.StatusUnauthorized {
			t.Errorf("%s with %s: %d", route.path, route.perm, got)
		}
		if got := status(route.method, route.path, elsewhere); got != http.StatusForbidden {
			t.Errorf("%s with a token for another scope: %d, want 403", route.path, got)
		}
		if got := status(route.method, route.path, token("admin", route.perm)); got == http.StatusForbidden || got == http.StatusUnauthorized {
			t.Errorf("%s with a token for %s: %d", route.path, route.perm, got)
		}
	}
	if len(s.GetMigrations()) != 0 {
		t.Error("an empty body recorded a migration")
	}
}

// The VM name comes from the caller and must stay one path segment of the
// signed request to the agent.
func TestVMSnapshotsEscapesName(t *testing.T) {
	var path, query string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query = r.URL.Path, r.URL.RawQuery
		w.Write([]byte(`{"snapshots":[]}`))
	}))
	defer agent.Close()
	u, _ := url.Parse(agent.URL)
	port, _ := strconv.Atoi(u.Port())
	s := newTestStore(t)
	s.hosts["hv01"] = &models.Host{ID: "hv01", IP: u.Hostname(), AgentPort: port}
	for _, name := range []string{"web 01", "a?b=c", "50%"} {
		w := httptest.NewRecorder()
		handleVMSnapshots(s)(w, httptest.NewRequest("GET", "/api/vms/snapshots?host=hv01&vm="+url.QueryEscape(name), nil))
		if w.Code != http.StatusOK || path != "/snapshots/"+name || query != "" {
			t.Errorf("%q: status %d, agent saw path %q query %q", name, w.Code, path, query)
		}
	}
}
