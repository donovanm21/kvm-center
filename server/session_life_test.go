package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// An event stream stays open for hours. It must end with the access it was
// opened with, at the next event or at the next heartbeat.
func TestEventStreamEndsWithItsAccess(t *testing.T) {
	old := sseHeartbeat
	defer func() { sseHeartbeat = old }()
	for name, end := range map[string]func(s *Store, session string){
		"signed out": func(s *Store, session string) { s.DeleteSession(session) },
		"user disabled": func(s *Store, _ string) {
			_ = s.UpdateUser("u1", func(u *models.User) error { u.Enabled = false; return nil })
		},
	} {
		for _, wake := range []string{"event", "heartbeat"} {
			t.Run(name+" "+wake, func(t *testing.T) {
				sseHeartbeat = time.Hour
				if wake == "heartbeat" {
					sseHeartbeat = 50 * time.Millisecond
				}
				s := newTestStore(t)
				s.hub = NewSSEHub()
				session, _ := s.CreateSession("u1", "test")
				expires := s.GetSession(session.Token).ExpiresAt
				srv := httptest.NewServer(authMiddleware(s, handleSSEEvents(s, s.hub)))
				defer srv.Close()
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/api/events", nil)
				req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if _, err := resp.Body.Read(make([]byte, 64)); err != nil {
					t.Fatal(err)
				}
				if got := s.GetSession(session.Token); !got.ExpiresAt.Equal(expires) {
					t.Error("the open stream extended the session")
				}
				end(s, session.Token)
				ended := make(chan string, 1)
				go func() {
					rest, _ := io.ReadAll(resp.Body)
					ended <- string(rest)
				}()
				if wake == "event" {
					s.hub.Publish(EventInventory, map[string]any{"host_id": "hv1"})
				}
				select {
				case rest := <-ended:
					if wake == "event" && rest != "" {
						t.Errorf("still delivered %q", rest)
					}
				case <-time.After(5 * time.Second):
					t.Error("the stream is still open")
					srv.CloseClientConnections()
				}
			})
		}
	}
}

func TestSessionCookieIsSecureBehindAnHTTPSProxy(t *testing.T) {
	for proto, want := range map[string]bool{"": false, "http": false, "https": true} {
		s := newTestStore(t)
		for path, handler := range map[string]http.HandlerFunc{
			"/api/auth/me":     handleAuthMe(s),
			"/api/auth/logout": handleAuthLogout(s),
		} {
			session, _ := s.CreateSession("u1", "test")
			r := httptest.NewRequest(http.MethodPost, path, nil)
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
			if proto != "" {
				r.Header.Set("X-Forwarded-Proto", proto)
			}
			w := httptest.NewRecorder()
			authMiddleware(s, handler).ServeHTTP(w, r)
			cookies := w.Result().Cookies()
			if len(cookies) == 0 {
				t.Fatalf("%s: no cookie, %d", path, w.Code)
			}
			for _, c := range cookies {
				if c.Name == sessionCookieName && c.Secure != want {
					t.Errorf("%s via %q: Secure is %v", path, proto, c.Secure)
				}
			}
		}
	}
}
