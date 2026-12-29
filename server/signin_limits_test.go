package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientIPBelievesOnlyWhatTrustedProxiesWrote(t *testing.T) {
	old := trustedProxyCIDRs
	defer func() { trustedProxyCIDRs = old }()
	t.Setenv("KVM_CENTER_TRUSTED_PROXIES", "10.0.0.5, 10.0.1.0/28, fd00::5")
	loadTrustedProxies()
	for _, c := range []struct {
		name, peer string
		forwarded  []string
		want       string
	}{
		{"no proxy", "192.0.2.7:1234", nil, "192.0.2.7"},
		{"header from a stranger", "192.0.2.7:1234", []string{"198.51.100.1"}, "192.0.2.7"},
		{"proxy", "10.0.0.5:1234", []string{"192.0.2.7"}, "192.0.2.7"},
		{"client sent its own header", "10.0.0.5:1234", []string{"198.51.100.1, 192.0.2.7"}, "192.0.2.7"},
		{"client named a proxy", "10.0.0.5:1234", []string{"198.51.100.1, 10.0.0.5, 192.0.2.7"}, "192.0.2.7"},
		{"two proxies", "10.0.0.5:1234", []string{"198.51.100.1, 192.0.2.7, 10.0.1.3"}, "192.0.2.7"},
		{"repeated header", "10.0.0.5:1234", []string{"198.51.100.1", "192.0.2.7"}, "192.0.2.7"},
		{"with a port", "10.0.0.5:1234", []string{"192.0.2.7:5555"}, "192.0.2.7"},
		{"IPv6", "[fd00::5]:1234", []string{"2001:db8::7"}, "2001:db8::7"},
		{"IPv6 with a port", "[fd00::5]:1234", []string{"[2001:db8::7]:5555"}, "2001:db8::7"},
		{"not an address", "10.0.0.5:1234", []string{"192.0.2.7, unknown"}, "10.0.0.5"},
		{"proxy without the header", "10.0.0.5:1234", nil, "10.0.0.5"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.peer
		for _, v := range c.forwarded {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := clientIP(r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFailedSignInsLeaveABoundedTrace(t *testing.T) {
	resetLoginThrottle(t)
	defer resetLoginThrottle(t)
	s := newTestStore(t)
	r := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"`+strings.Repeat("x", 1<<19)+`","password":"p"}`))
	w := httptest.NewRecorder()
	handleAuthLogin(s)(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	s.mu.RLock()
	for _, ev := range s.audit {
		if len(ev.ActorName) > loginNameMax {
			t.Errorf("the audit log keeps a name of %d bytes", len(ev.ActorName))
		}
	}
	s.mu.RUnlock()
	for key := range loginAttempts {
		if len(key) > loginNameMax+64 {
			t.Errorf("the throttle keeps a key of %d bytes", len(key))
		}
	}

	for range loginFailureLimit {
		loginThrottleRecordFailure("alice", "192.0.2.7")
	}
	for i := range loginBucketsMax + 50 {
		loginThrottleRecordFailure(fmt.Sprint("made-up-", i), "192.0.2.7")
	}
	if n := len(loginAttempts); n > loginBucketsMax {
		t.Errorf("%d buckets, want at most %d", n, loginBucketsMax)
	}
	if loginThrottleCheck("alice", "192.0.2.7") <= 0 {
		t.Error("a flood of other names lifted a lock")
	}
	for _, a := range loginAttempts {
		a.firstFail, a.lockedTill = a.firstFail.Add(-time.Hour), time.Time{}
	}
	loginThrottleRecordFailure("later", "192.0.2.7")
	if n := len(loginAttempts); n != 1 {
		t.Errorf("%d buckets after all but one expired", n)
	}
}

func TestNewPasswordOrDisablingEndsSessions(t *testing.T) {
	for name, body := range map[string]string{"password": `{"password":"new-password"}`, "disabled": `{"enabled":false}`} {
		s := newTestStore(t)
		held, _ := s.CreateSession("u1", "stolen")
		own, _ := s.CreateSession("u1", "own")
		request := func(body string) {
			r := httptest.NewRequest(http.MethodPut, "/api/users/u1", strings.NewReader(body))
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: own.Token})
			w := httptest.NewRecorder()
			handleUserUpdate(s)(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", name, w.Code, w.Body)
			}
		}
		request(`{"email":"alice@example.test"}`)
		if s.GetSession(held.Token) == nil {
			t.Fatalf("%s: a new email address ended a session", name)
		}
		request(body)
		if s.GetSession(held.Token) != nil {
			t.Errorf("%s: the other session still works", name)
		}
		if s.GetSession(own.Token) == nil {
			t.Errorf("%s: the caller was signed out", name)
		}
	}
}

func TestNewPasswordOfAnExistingUserNeedsEightCharacters(t *testing.T) {
	s := newTestStore(t)
	change := func(password string) int {
		w := httptest.NewRecorder()
		handleUserUpdate(s)(w, httptest.NewRequest(http.MethodPut, "/api/users/u1", strings.NewReader(`{"password":"`+password+`"}`)))
		return w.Code
	}
	before := s.GetUserByID("u1").PasswordHash
	if code := change("1234567"); code != http.StatusBadRequest || s.GetUserByID("u1").PasswordHash != before {
		t.Errorf("seven characters: %d", code)
	}
	if code := change(""); code != http.StatusOK || s.GetUserByID("u1").PasswordHash != before {
		t.Errorf("an empty password must leave the old one: %d", code)
	}
	if code := change("12345678"); code != http.StatusOK || s.GetUserByID("u1").PasswordHash == before {
		t.Errorf("eight characters: %d", code)
	}
}
