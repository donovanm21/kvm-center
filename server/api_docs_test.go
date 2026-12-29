package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// Every address in the API page and in the skill must be one that the server
// registers.
func TestDocumentedAddressesAreRegistered(t *testing.T) {
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	pattern := regexp.MustCompile(`mux\.Handle(?:Func)?\("(/[^"]+)"|^\t\t"(/api/[^"]+)": +\{"`)
	for _, name := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(source), "\n") {
			for _, m := range pattern.FindAllStringSubmatch(line, -1) {
				registered[m[1]+m[2]] = true
			}
		}
	}
	known := func(path string) bool {
		if registered[path] {
			return true
		}
		// "/api/hosts/" serves everything below it, but only what the page
		// writes as a variable part is taken on trust.
		dir, rest, found := strings.Cut(path, "<")
		return found && rest != "" && registered[dir]
	}
	// These come from the agent.
	agents := map[string]bool{"/command-outcome": true}
	call := regexp.MustCompile("(?:GET|POST|PUT|PATCH|DELETE)(?:/(?:GET|POST|PUT|PATCH|DELETE))* +(/[A-Za-z0-9_./<>{}*-]+)")
	for _, name := range []string{"docs/api.md", "../skill/SKILL.md", "../skill/TOOL.md"} {
		page, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, m := range call.FindAllStringSubmatch(string(page), -1) {
			path := strings.NewReplacer("{", "<", "}", ">", "*", "<file>").Replace(strings.TrimRight(m[1], "."))
			if agents[path] || path == "/command" {
				continue
			}
			found++
			if !known(path) {
				t.Errorf("%s names %s, which the server does not have", name, path)
			}
		}
		if found < 8 {
			t.Errorf("%s: only %d addresses recognised", name, found)
		}
	}
}

func TestCollectionsCreateOnPOST(t *testing.T) {
	s := newTestStore(t)
	for _, tc := range []struct {
		list, create http.HandlerFunc
		body         string
		count        func() int
	}{
		{handleUsersList(s), handleUsersCreate(s), `{"username":"documented","password":"synthetic-password","role_ids":["role_viewer"],"enabled":true}`, func() int { return len(s.ListUsers()) }},
		{handleGroupsList(s), handleGroupsCreate(s), `{"name":"documented"}`, func() int { return len(s.ListGroups()) }},
		{handleRolesList(s), handleRolesCreate(s), `{"name":"documented","permissions":["` + models.PermVMConsole + `"]}`, func() int { return len(s.ListRoles()) }},
	} {
		h, before := listOrCreate(tc.list, tc.create), tc.count()
		for method, want := range map[string]int{http.MethodGet: 200, http.MethodPost: 200, http.MethodPut: 405, http.MethodDelete: 405} {
			w := httptest.NewRecorder()
			h(w, httptest.NewRequest(method, "/", strings.NewReader(tc.body)))
			if w.Code != want {
				t.Errorf("%s: status %d, want %d: %s", method, w.Code, want, w.Body)
			}
		}
		if got := tc.count(); got != before+1 {
			t.Errorf("%d entries after creating one, before %d", got, before)
		}
	}
}
