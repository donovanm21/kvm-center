package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// An open console is a screen and a keyboard. It must end with the access it
// was opened with, on the browser's side and on the agent's.
func TestConsoleEndsWithItsAccess(t *testing.T) {
	old := consoleRecheck
	consoleRecheck = 20 * time.Millisecond
	defer func() { consoleRecheck = old }()
	for name, tc := range map[string]struct {
		end   func(s *Store, session, token string)
		token bool
		stays bool
	}{
		"nothing changed": {end: func(*Store, string, string) {}, stays: true},
		"signed out":      {end: func(s *Store, session, _ string) { s.DeleteSession(session) }},
		"user disabled": {end: func(s *Store, _, _ string) {
			_ = s.UpdateUser("u1", func(u *models.User) error { u.Enabled = false; return nil })
		}},
		"role taken away": {end: func(s *Store, _, _ string) {
			_ = s.UpdateUser("u1", func(u *models.User) error { u.RoleIDs = []string{"role_viewer"}; return nil })
		}},
		"consoles turned off": {end: func(s *Store, _, _ string) {
			f := s.GetFeatures()
			f.DisableConsole = true
			s.SetFeatures(f)
		}},
		"token revoked": {token: true, end: func(s *Store, _, token string) { _ = s.RevokeAPIToken(token) }},
	} {
		t.Run(name, func(t *testing.T) {
			agentClosed := make(chan struct{})
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, _, err := serverWSUpgrade(w, r)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				_, _ = conn.Read(make([]byte, 1))
				close(agentClosed)
			}))
			defer agent.Close()
			host, portText, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
			port, _ := strconv.Atoi(portText)

			s := newTestStore(t)
			_ = s.UpdateUser("u1", func(u *models.User) error { u.RoleIDs = []string{"role_operator"}; return nil })
			s.mu.Lock()
			s.hosts["hv1"] = &models.Host{ID: "hv1", IP: host, AgentPort: port}
			s.mu.Unlock()
			session, _ := s.CreateSession("u1", "test")
			credential, tokenID := "Cookie: "+sessionCookieName+"="+session.Token, ""
			if tc.token {
				full, record, err := s.CreateAPIToken("ci", "u1", "user", time.Time{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				credential, tokenID = "Authorization: Bearer "+full, record.ID
			}
			srv := httptest.NewServer(authMiddleware(s, requirePerm(s, models.PermVMConsole, handleConsoleWSProxy(s))))
			defer srv.Close()

			browser, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer browser.Close()
			fmt.Fprintf(browser, "GET /api/console-ws/hv1/vm HTTP/1.1\r\nHost: test\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
				"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGVzdA==\r\n%s\r\n\r\n", credential)
			resp, err := http.ReadResponse(bufio.NewReader(browser), nil)
			if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("console not opened: %v %v", resp, err)
			}

			opened := func() int {
				_, n := s.GetAuditEvents(AuditFilter{Action: AuditConsoleOpen, ActorID: "u1"})
				return n
			}
			for i := 0; i < 100 && opened() == 0; i++ {
				time.Sleep(10 * time.Millisecond)
			}
			if n := opened(); n != 1 {
				t.Errorf("%d audit entries for one console", n)
			}

			tc.end(s, session.Token, tokenID)
			if tc.stays {
				select {
				case <-agentClosed:
					t.Error("a permitted console was closed")
				case <-time.After(300 * time.Millisecond):
				}
				return
			}
			select {
			case <-agentClosed:
			case <-time.After(3 * time.Second):
				t.Fatal("the agent's side is still open")
			}
			_ = browser.SetReadDeadline(time.Now().Add(3 * time.Second))
			if n, err := browser.Read(make([]byte, 1)); err == nil || n != 0 {
				t.Error("the browser's side is still open")
			}
		})
	}
}

func TestConsoleTokenIsAudited(t *testing.T) {
	s := newTestStore(t)
	_ = s.UpdateUser("u1", func(u *models.User) error { u.RoleIDs = []string{"role_operator"}; return nil })
	s.mu.Lock()
	s.hosts["hv1"] = &models.Host{ID: "hv1", IP: "192.0.2.1"}
	s.mu.Unlock()
	session, _ := s.CreateSession("u1", "test")
	r := httptest.NewRequest(http.MethodPost, "/api/vms/console-token?host=hv1&vm=web", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
	w := httptest.NewRecorder()
	authMiddleware(s, handleConsoleToken(s)).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	events, _ := s.GetAuditEvents(AuditFilter{Action: AuditConsoleOpen})
	if len(events) != 1 || events[0].ActorID != "u1" || events[0].Resource != "vm/web" || events[0].Detail["route"] != "agent" {
		t.Errorf("audit entries: %+v", events)
	}
}
