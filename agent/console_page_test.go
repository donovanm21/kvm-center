package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// The browser gets everything the console needs from the agent.
func TestConsolePageNeedsNoOtherServer(t *testing.T) {
	var page strings.Builder
	if err := consoleTmpl.Execute(&page, map[string]any{"VMName": "web", "VMNameJS": `"web"`, "Token": "t", "Exp": "1", "Nonce": "n"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), "https://") {
		t.Error("the page names another server")
	}
	script := regexp.MustCompile(`import\('([^']+)'\)`).FindStringSubmatch(page.String())
	if script == nil {
		t.Fatal("the page imports nothing")
	}
	w := httptest.NewRecorder()
	commandMux().ServeHTTP(w, httptest.NewRequest(http.MethodGet, script[1], nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "export default class RFB") {
		t.Errorf("%s: status %d", script[1], w.Code)
	}
}
