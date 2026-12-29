package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A denied request is what an administrator looks for in the audit log, so the
// entry has to say who it was and how.
func TestDeniedRequestNamesUserAddressAndToken(t *testing.T) {
	s := newTestStore(t)
	authDenyMu.Lock()
	clear(authDenyLast)
	authDenyMu.Unlock()
	if err := s.CreateRole(&models.Role{ID: "r", Name: "r", Permissions: []string{models.PermVMView}}); err != nil {
		t.Fatal(err)
	}
	s.users["u"] = &models.User{ID: "u", Username: "ann", Enabled: true, RoleIDs: []string{"r"}}
	session, err := s.CreateSession("u", "test")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := s.CreateAPIToken("ci", "u", "user", time.Time{}, []string{models.PermVMView})
	if err != nil {
		t.Fatal(err)
	}
	h := authMiddleware(s, requirePerm(s, "user.manage", http.NotFoundHandler()))
	for _, via := range []string{"", "token:"} {
		r := httptest.NewRequest(http.MethodGet, "/api/users", nil)
		r.RemoteAddr = "192.0.2.7:1234"
		if via == "" {
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
		} else {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		events, _ := s.GetAuditEvents(AuditFilter{Action: AuditAuthDenied})
		if w.Code != http.StatusForbidden || len(events) == 0 {
			t.Fatalf("status %d, %d entries", w.Code, len(events))
		}
		found := false
		for _, ev := range events {
			if ev.ActorName != "ann" || ev.ActorIP != "192.0.2.7" || ev.Error == "" {
				t.Errorf("%+v", ev)
			}
			found = found || (via == "") == (ev.Detail["via"] == "")
		}
		if !found {
			t.Errorf("via %q is missing", via)
		}
	}
}
