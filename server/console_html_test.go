package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/novnc"
)

// A management network often has no way to the internet, and what a page
// loads from elsewhere runs with the operator's session.
func TestConsolePageNeedsNoOtherServer(t *testing.T) {
	var page strings.Builder
	if err := serverConsoleTmpl.Execute(&page, map[string]string{"VMName": "web", "HostID": "hv1"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page.String(), "https://") || !strings.Contains(page.String(), "import('"+novnc.Script+"')") {
		t.Error("the page loads noVNC from elsewhere")
	}
	w := httptest.NewRecorder()
	securityHeaders(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/console/hv1/web", nil))
	if csp := w.Header().Get("Content-Security-Policy"); csp == "" || strings.Contains(csp, "https:") {
		t.Errorf("the policy allows other servers: %s", csp)
	}
}
