package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The bodies are what the Settings → Providers form sends for each kind.
func TestIDPCreateRequiresClientIDOnlyForOAuth(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"saml", `{"enabled":true,"kind":"saml","name":"SAML SSO","saml":{"metadata_url":"https://idp.example.test/metadata"}}`, http.StatusOK},
		{"ldap", `{"enabled":true,"kind":"ldap","name":"Directory","ldap":{"url":"ldaps://dc.example.test"}}`, http.StatusOK},
		{"oidc without client id", `{"enabled":true,"kind":"oidc","name":"SSO"}`, http.StatusBadRequest},
		{"oidc", `{"enabled":true,"kind":"oidc","name":"SSO","client_id":"synthetic"}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handleIDPsCreate(newTestStore(t)).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/idps", strings.NewReader(tc.body)))
			if w.Code != tc.want {
				t.Fatalf("status %d %s, want %d", w.Code, w.Body, tc.want)
			}
		})
	}
}
