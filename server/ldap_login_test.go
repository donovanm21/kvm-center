package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	ldap "github.com/go-ldap/ldap/v3"

	"kvm-center/internal/models"
)

func TestLDAPFilterTakesTheNameInEveryPlace(t *testing.T) {
	for filter, want := range map[string]string{
		"(uid=%s)":                             `(uid=a%s\2a)`,
		"(|(uid=%s)(mail=%s))":                 `(|(uid=a%s\2a)(mail=a%s\2a))`,
		"(|(uid={username})(mail={username}))": `(|(uid=a%s\2a)(mail=a%s\2a))`,
		"(&(objectClass=person)(cn=%s))":       `(&(objectClass=person)(cn=a%s\2a))`,
	} {
		got := ldapFilter(filter, "a%s*")
		if got != want {
			t.Errorf("%s became %s, want %s", filter, got, want)
		}
		if _, err := ldap.CompileFilter(got); err != nil {
			t.Errorf("%s: %v", got, err)
		}
	}
}

// Active Directory's ID is no text. The account must still be found after the
// server saved and loaded it, also when an earlier version saved the bytes.
func TestDirectoryAccountIsFoundAfterARestart(t *testing.T) {
	raw := "\x8f\x01\xfeA\x00\xc3(\xa0\x9d\"\\z\xff\xf0\x9f\x92"
	const guid = "8f01fe4100c328a09d225c7afff09f92"
	path := t.TempDir() + "/state.json"
	store := NewStore(path)
	for i, name := range []string{"alice_2", "alice", "alice_3"} { // the oldest is alice
		if err := store.CreateUser(&models.User{Username: name, Enabled: true, CreatedAt: time.Unix(int64(100+(i-1)*(i-1)), 0),
			ExternalIDs: []models.ExternalIdentity{{ProviderID: "ad", Subject: raw}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SaveChecked(); err != nil {
		t.Fatal(err)
	}
	store = NewStore(path)
	if store.FindUserByExternalID("ad", raw) != nil {
		t.Fatal("the bytes were saved as they are; this test proves nothing")
	}
	store.adoptRawGUID("other", raw, guid)
	if store.FindUserByExternalID("other", guid) != nil {
		t.Error("an account of another directory was taken")
	}
	store.adoptRawGUID("ad", raw, guid)
	if err := store.SaveChecked(); err != nil {
		t.Fatal(err)
	}
	store = NewStore(path)
	if u := store.FindUserByExternalID("ad", guid); u == nil || u.Username != "alice" {
		t.Fatalf("found %+v, want the oldest account", u)
	}
	store.adoptRawGUID("ad", raw, guid) // the next sign-in
	n := 0
	for _, u := range store.ListUsers() {
		for _, ext := range u.ExternalIDs {
			if ext.Subject == guid {
				n++
			}
		}
	}
	if n != 1 {
		t.Errorf("%d accounts have the directory's ID, want 1", n)
	}
}

// ldapTLV is one BER element.
func ldapTLV(tag byte, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	return append([]byte{tag, byte(len(body))}, body...)
}

// fakeDirectory answers every bind but the first with userCode, and finds one
// user for every search. The first bind on a connection is the service account.
// With a certificate it can also do StartTLS.
func fakeDirectory(t *testing.T, userCode byte, certs ...tls.Certificate) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	result := func(tag, code byte) []byte {
		return ldapTLV(tag, ldapTLV(0x0a, []byte{code}), ldapTLV(0x04), ldapTLV(0x04))
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				binds := 0
				for {
					buf := make([]byte, 4096)
					n, err := c.Read(buf)
					if err != nil || n < 6 {
						return
					}
					i := 2
					if buf[1]&0x80 != 0 { // long length
						i += int(buf[1] & 0x7f)
					}
					id, op := buf[i:i+3], buf[i+3]
					reply := func(body []byte) { _, _ = c.Write(ldapTLV(0x30, id, body)) }
					switch op {
					case 0x60: // bind
						if binds++; binds == 1 {
							reply(result(0x61, 0))
						} else {
							reply(result(0x61, userCode))
						}
					case 0x63: // search
						reply(ldapTLV(0x64, ldapTLV(0x04, []byte("uid=dora")), ldapTLV(0x30)))
						reply(result(0x65, 0))
					case 0x77: // extended request: StartTLS
						reply(result(0x78, 0))
						c = tls.Server(c, &tls.Config{Certificates: certs})
					default:
						return
					}
				}
			}()
		}
	}()
	return "ldap://" + l.Addr().String()
}

// A directory that cannot be asked looked like a wrong password everywhere,
// also in the audit log.
func TestDirectoryFailureIsInTheAuditLog(t *testing.T) {
	useTestSecretKey(t)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	down := "ldap://" + closed.Addr().String()
	closed.Close()
	for name, tc := range map[string]struct{ url, via, detail string }{
		"down":           {down, "ldap", "corp: ldap dial"},
		"busy":           {fakeDirectory(t, 51), "ldap", "corp: ldap user bind"},
		"wrong password": {fakeDirectory(t, 49), "local", "invalid credentials"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			if err := s.CreateIDP(&models.IdentityProvider{Name: "corp", Kind: "ldap", Enabled: true, LDAP: &models.LDAPConfig{
				URL: tc.url, UserBaseDN: "dc=test", UserFilter: "(uid=%s)", BindDN: "cn=svc", BindPassword: "svc",
			}}); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"dora","password":"pw-not-logged"}`))
			loginThrottleClear("dora", clientIP(r))
			handleAuthLogin(s)(w, r)
			if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "ldap") {
				t.Errorf("answer %d %s, want a plain 401", w.Code, w.Body)
			}
			events, _ := s.GetAuditEvents(AuditFilter{})
			if len(events) == 0 {
				t.Fatal("nothing in the audit log")
			}
			e := events[0]
			if e.Detail["via"] != tc.via || !strings.Contains(e.Error, tc.detail) || strings.Contains(e.Error, "pw-not-logged") {
				t.Errorf("audited via %q: %q, want %q: %q", e.Detail["via"], e.Error, tc.via, tc.detail)
			}
		})
	}
}

// StartTLS is preselected for a new directory. It worked only when the check of
// the certificate was switched off.
func TestDirectoryStartTLSChecksTheCertificate(t *testing.T) {
	useTestSecretKey(t)
	web := httptest.NewTLSServer(nil) // its certificate is for 127.0.0.1, not for localhost
	defer web.Close()
	directory := fakeDirectory(t, 0, web.TLS.Certificates...)
	known := x509.NewCertPool()
	known.AddCert(web.Certificate())
	defer func(old *x509.CertPool) { ldapRootCAs = old }(ldapRootCAs)
	for name, tc := range map[string]struct {
		url     string
		roots   *x509.CertPool
		skip    bool
		refused string
	}{
		"valid":             {directory, known, false, ""},
		"other name":        {strings.Replace(directory, "127.0.0.1", "localhost", 1), known, false, "not localhost"},
		"unknown authority": {directory, x509.NewCertPool(), false, "unknown authority"},
		"not checked":       {directory, x509.NewCertPool(), true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ldapRootCAs = tc.roots
			password, err := EncryptSecret("svc")
			if err != nil {
				t.Fatal(err)
			}
			subject, _, _, _, err := ldapAuthenticate(&models.IdentityProvider{Kind: "ldap", LDAP: &models.LDAPConfig{
				URL: tc.url, StartTLS: true, InsecureSkipVerify: tc.skip,
				UserBaseDN: "dc=test", UserFilter: "(uid=%s)", BindDN: "cn=svc", BindPassword: password,
			}}, "dora", "synthetic-password")
			if tc.refused == "" && (err != nil || subject != "uid=dora") {
				t.Errorf("signed in as %q, %v", subject, err)
			}
			if tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
				t.Errorf("error %v, want one with %q", err, tc.refused)
			}
		})
	}
}

// A directory checks only a password, so a user who turned on two-factor
// authentication has to give a code too. It works for one sign-in.
func TestDirectorySignInAsksForTheCode(t *testing.T) {
	useTestSecretKey(t)
	s := newTestStore(t)
	p := &models.IdentityProvider{Name: "corp", Kind: "ldap", Enabled: true, LDAP: &models.LDAPConfig{
		URL: fakeDirectory(t, 0), UserBaseDN: "dc=test", UserFilter: "(uid=%s)", BindDN: "cn=svc", BindPassword: "svc",
	}}
	if err := s.CreateIDP(p); err != nil {
		t.Fatal(err)
	}
	login := func(code string) (int, bool) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"dora","password":"pw","totp_code":"`+code+`"}`))
		loginThrottleClear("dora", clientIP(r))
		handleAuthLogin(s)(w, r)
		return w.Code, len(w.Result().Cookies()) > 0
	}
	want := func(step, code string, status int, session bool) {
		t.Helper()
		if got, cookie := login(code); got != status || cookie != session {
			t.Errorf("%s: status %d and session %v, want %d and %v", step, got, cookie, status, session)
		}
	}
	want("without two-factor authentication", "", 200, true)
	secret, _ := newTOTPSecret()
	dora := s.GetUserByUsername("dora")
	if err := s.UpdateUser(dora.ID, func(u *models.User) error { u.TOTPEnabled, u.TOTPSecret = true, secret; return nil }); err != nil {
		t.Fatal(err)
	}
	code, _ := totpCode(secret, time.Now())
	other := "000000"
	if verifyTOTP(secret, other) {
		other = "000001"
	}
	want("no code", "", 202, false)
	want("wrong code", other, 401, false)
	want("right code", code, 200, true)
	want("the same code again", code, 401, false)

	// The user turns it off with the password of the directory.
	off := func(password string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/disable", strings.NewReader(`{"password":"`+password+`"}`))
		handleTOTPDisable(s)(w, r.WithContext(context.WithValue(r.Context(), userCtxKey, s.GetUserByID(dora.ID))))
		return w.Code
	}
	setURL := func(url string) {
		if err := s.UpdateIDP(p.ID, func(p *models.IdentityProvider) error { p.LDAP.URL, p.LDAP.BindPassword = url, "svc"; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	setURL(fakeDirectory(t, 49))
	loginThrottleClear("dora", clientIP(httptest.NewRequest(http.MethodPost, "/", nil)))
	for i, status := range []int{401, 401, 401, 401, 401, 429} { // no endless guessing with a stolen session
		if got := off("guess"); got != status {
			t.Errorf("guess %d: %d, want %d", i+1, got, status)
		}
	}
	loginThrottleClear("dora", clientIP(httptest.NewRequest(http.MethodPost, "/", nil)))
	if !s.GetUserByID(dora.ID).TOTPEnabled {
		t.Fatal("a wrong password turned it off")
	}
	setURL(fakeDirectory(t, 0))
	if got := off("pw"); got != 200 || s.GetUserByID(dora.ID).TOTPEnabled {
		t.Errorf("with the right password: %d, still on: %v", got, s.GetUserByID(dora.ID).TOTPEnabled)
	}
}

func TestAdministratorTurnsTwoFactorAuthenticationOff(t *testing.T) {
	s := newTestStore(t)
	u := &models.User{Username: "eve", Enabled: true, TOTPEnabled: true, TOTPSecret: "ABC"}
	if err := s.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	put := func(body string) int {
		w := httptest.NewRecorder()
		handleUserUpdate(s)(w, httptest.NewRequest(http.MethodPut, "/api/users/"+u.ID, strings.NewReader(body)))
		return w.Code
	}
	if got := put(`{"email":"eve@test"}`); got != 200 || !s.GetUserByID(u.ID).TOTPEnabled {
		t.Errorf("another edit: %d, on: %v", got, s.GetUserByID(u.ID).TOTPEnabled)
	}
	if got := put(`{"totp_enabled":true}`); got != 400 {
		t.Errorf("turning it on for somebody else: %d, want 400", got)
	}
	if got := put(`{"totp_enabled":false}`); got != 200 || s.GetUserByID(u.ID).TOTPEnabled || s.GetUserByID(u.ID).TOTPSecret != "" {
		t.Errorf("turning it off: %d, %+v", got, s.GetUserByID(u.ID))
	}
	events, _ := s.GetAuditEvents(AuditFilter{})
	if !slices.ContainsFunc(events, func(e *models.AuditEvent) bool {
		return e.Action == AuditUserUpdate && e.Success && e.Detail["totp_enabled"] == "false"
	}) {
		t.Error("turning it off is not in the audit log")
	}
}
