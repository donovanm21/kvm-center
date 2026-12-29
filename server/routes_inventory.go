package main

import (
	"net/http"
	"strings"
)

// registerInventoryRoutes mounts the routes that read the fleet's hosts, VMs,
// storage and migrations. A session or token alone is not enough for any of
// them: single sign-on creates accounts without a role, and a token may be
// limited to other scopes.
func registerInventoryRoutes(mux *http.ServeMux, store *Store) {
	for path, route := range map[string]struct {
		perm    string
		handler http.Handler
	}{
		"/api/hosts":          {"host.view", handleGetHosts(store)},
		"/api/vms":            {"vm.view", handleGetVMs(store)},
		"/api/vms/snapshots":  {"vm.view", handleVMSnapshots(store)},
		"/api/vms/screenshot": {"vm.console", handleVMScreenshot(store)},
		"/api/storage":        {"storage.view", handleGetStorage(store)},
		"/api/migrations":     {"vm.view", handleGetMigrations(store)},
		"/api/migrate-status": {"vm.view", handleMigrateStatus(store)},
		// Writes a record without migrating anything.
		"/api/migrations/record": {"vm.migrate", handlePostMigration(store)},
	} {
		mux.Handle(path, requirePerm(store, route.perm, route.handler))
	}
	mux.Handle("/api/hosts/", hostDetailRoute(store))
	// Subtree match: more specific /api/vms/ routes win, the rest is a UUID.
	mux.Handle("/api/vms/", vmDetailRoute(store))
}

// hostDetailRoute serves everything under /api/hosts/. Maintenance routes
// share the prefix; dispatch by suffix.
func hostDetailRoute(store *Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/maintenance/enter"):
			requirePerm(store, "host.manage", http.HandlerFunc(handleMaintenanceEnter(store))).ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/maintenance/exit"):
			requirePerm(store, "host.manage", http.HandlerFunc(handleMaintenanceExit(store))).ServeHTTP(w, r)
		// v5.56.0 — operator-acknowledged "expected down" state.
		// `clear` suffix must be checked before `expected-down` to avoid
		// the prefix swallowing the more specific route.
		case strings.HasSuffix(r.URL.Path, "/expected-down/clear"):
			requirePerm(store, "host.manage", http.HandlerFunc(handleHostExpectedDownClear(store))).ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/expected-down"):
			requirePerm(store, "host.manage", http.HandlerFunc(handleHostExpectedDownSet(store))).ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/history"):
			requirePerm(store, "host.view", handleHostHistory(store)).ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/metrics"):
			requirePerm(store, "host.view", handleHostMetrics(store)).ServeHTTP(w, r)
		// v5.58.0 — storage-pool lifecycle. Match before the generic
		// DELETE catch-all so DELETE /api/hosts/<id>/storage/pools/<n>
		// doesn't route to handleDeleteHost (which would 404 the host).
		case strings.Contains(r.URL.Path, "/storage/pools"):
			requirePerm(store, "storage.upload", http.HandlerFunc(handleStoragePools(store))).ServeHTTP(w, r)
		case r.Method == http.MethodDelete:
			requirePerm(store, "host.manage", http.HandlerFunc(handleDeleteHost(store))).ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/update-agent"):
			requirePerm(store, "host.manage", http.HandlerFunc(handleUpdateAgent(store))).ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/unretire"):
			requirePerm(store, "host.manage", http.HandlerFunc(handleUnretireHost(store))).ServeHTTP(w, r)
		default:
			requirePerm(store, "host.view", handleGetHost(store)).ServeHTTP(w, r)
		}
	})
}
