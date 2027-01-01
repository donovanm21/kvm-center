package main

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestEventStreamTracksSessionPermissions(t *testing.T) {
	old := sseHeartbeat
	sseHeartbeat = 50 * time.Millisecond
	defer func() { sseHeartbeat = old }()
	s := newTestStore(t)
	s.users["u1"].RoleIDs = []string{"operator"}
	grant := func(perms ...string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.roles["operator"] = &models.Role{ID: "operator", Permissions: perms}
	}
	grant(models.PermVMSnapshot)
	session, err := s.CreateSession("u1", "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(authMiddleware(s, handleSSEEvents(s, NewSSEHub())))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	open := func() *http.Response {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	expect := func(lines *bufio.Scanner, want string) {
		t.Helper()
		for lines.Scan() {
			if lines.Text() == "event: permissions" {
				if !lines.Scan() || lines.Text() != "data: "+want {
					t.Fatalf("expected %s, got %q", want, lines.Text())
				}
				return
			}
		}
		t.Fatalf("missing permissions %s: %v", want, lines.Err())
	}
	resp := open()
	defer resp.Body.Close()
	expiry := time.Now().Add(time.Minute)
	s.mu.Lock()
	s.sessions[session.Token].ExpiresAt = expiry
	s.mu.Unlock()
	lines := bufio.NewScanner(resp.Body)
	const granted = `{"permissions":["vm.snapshot"],"user_id":"u1"}`
	expect(lines, granted)
	grant()
	expect(lines, `{"permissions":[],"user_id":"u1"}`)
	grant(models.PermVMSnapshot)
	expect(lines, granted)
	if !s.GetSession(session.Token).ExpiresAt.Equal(expiry) {
		t.Fatal("permission updates extended idle session")
	}
	resp.Body.Close()
	again := open()
	defer again.Body.Close()
	expect(bufio.NewScanner(again.Body), granted)
}
