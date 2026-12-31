package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// Requests with a scoped token of an administrator, through the real auth
// middleware and the routes that check permissions themselves.
func scopedTokenClient(t *testing.T, scopes ...string) (*Store, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	s := newTestStore(t)
	s.users["u1"].RoleIDs = []string{"role_admin"}
	full, _, err := s.CreateAPIToken("scoped", "u1", "user", time.Time{}, scopes)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/tokens", requirePerm(s, "user.manage", handleAPITokens(s)))
	mux.Handle("/api/tokens/me", ownAccount(s, handleMyAPITokens(s)))
	mux.Handle("/api/tokens/me/", ownAccount(s, handleMyAPIToken(s)))
	mux.Handle("/api/auth/2fa/setup", ownAccount(s, handleTOTPSetup(s)))
	mux.Handle("/api/admin/command-log/evidence", commandEvidenceRoute(s))
	mux.HandleFunc("/api/tasks/recent", handleTasksRecent(s))
	mux.HandleFunc("/api/tasks/", handleTaskByID(s))
	handler := authMiddleware(s, mux)
	return s, func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+full)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
}

func TestScopedTokenCannotReachItsOwnersAccount(t *testing.T) {
	s, do := scopedTokenClient(t, "vm.view")
	other, rec, err := s.CreateAPIToken("other", "u1", "user", time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][3]string{
		{"POST", "/api/tokens/me", `{"name":"wider"}`},
		{"POST", "/api/tokens/me", `{"name":"longer","scopes":["vm.view"]}`},
		{"GET", "/api/tokens/me", ""},
		{"DELETE", "/api/tokens/me/" + rec.ID, ""},
		{"POST", "/api/auth/2fa/setup", ""},
	} {
		if w := do(c[0], c[1], c[2]); w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
	if n := len(s.ListAPITokens()); n != 2 {
		t.Errorf("%d tokens, want 2", n)
	}
	if s.LookupAPIToken(other) == nil {
		t.Error("the owner's other token was revoked")
	}
	if s.GetUserByID("u1").TOTPSecret != "" {
		t.Error("a second factor was enrolled")
	}
}

func TestFullTokenStillManagesItsOwnersAccount(t *testing.T) {
	for _, scopes := range [][]string{nil, {"admin"}} {
		_, do := scopedTokenClient(t, scopes...)
		if w := do("POST", "/api/tokens/me", `{"name":"next"}`); w.Code != http.StatusOK {
			t.Errorf("scopes %v: %d %s", scopes, w.Code, w.Body)
		}
	}
}

func TestScopedTokenCannotCreateAWiderSystemToken(t *testing.T) {
	_, do := scopedTokenClient(t, "user.manage", "vm.view")
	for body, want := range map[string]int{
		`{"name":"a"}`:                                    http.StatusForbidden,
		`{"name":"b","scopes":["admin"]}`:                 http.StatusForbidden,
		`{"name":"c","scopes":["vm.view","vm.delete"]}`:   http.StatusForbidden,
		`{"name":"d","scopes":["vm.view"]}`:               http.StatusOK,
		`{"name":"e","scopes":["vm.view","user.manage"]}`: http.StatusOK,
	} {
		if w := do("POST", "/api/tokens", body); w.Code != want {
			t.Errorf("%s: %d %s, want %d", body, w.Code, w.Body, want)
		}
	}
}

func TestScopedTokenSeesOnlyItsOwnersTasks(t *testing.T) {
	for scope, want := range map[string]int{"vm.view": 1, "user.manage": 2} {
		s, do := scopedTokenClient(t, scope)
		for id, actor := range map[string]string{"mine": "u1", "theirs": "u2"} {
			s.commandLog.Record(&models.CommandLogEntry{RequestID: id, Action: "START", ActorID: actor, SubmittedAt: time.Now(), Outcome: "success"})
		}
		var got struct{ Count int }
		if err := json.Unmarshal(do("GET", "/api/tasks/recent", "").Body.Bytes(), &got); err != nil || got.Count != want {
			t.Errorf("%s: %d tasks, want %d (%v)", scope, got.Count, want, err)
		}
		if w := do("GET", "/api/tasks/theirs", ""); (w.Code == http.StatusOK) != (want == 2) {
			t.Errorf("%s: another user's task: %d", scope, w.Code)
		}
	}
}

func TestEventsNameOnlyWhatTheSubscriberMayView(t *testing.T) {
	s := newTestStore(t)
	s.hub = NewSSEHub()
	s.roles["hosts"] = &models.Role{ID: "hosts", Permissions: []string{"host.view"}}
	s.users["u1"].RoleIDs = []string{"hosts"}
	session, _ := s.CreateSession("u1", "test")
	srv := httptest.NewServer(authMiddleware(s, handleSSEEvents(s, s.hub)))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(resp.Body)
	next := func() string {
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				return data
			}
		}
		t.Fatal(lines.Err())
		return ""
	}
	lines.Scan() // ": connected", so the subscription exists
	s.hub.Publish(EventInventory, map[string]any{"host_id": "hv1"})
	if got := next(); got != `{"host_id":"hv1"}` {
		t.Errorf("inventory event with host.view: %s", got)
	}
	s.hub.Publish(EventCommandProgress, map[string]any{"vm_name": "payroll"})
	if got := next(); got != "{}" {
		t.Errorf("command event without vm.view: %s", got)
	}
}
