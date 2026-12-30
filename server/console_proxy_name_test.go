package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// libvirt accepts "%" in the name of a VM. The path was decoded a second time.
func TestConsoleOfAVMWithAPercentSign(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/api/console/", handleConsolePage(newTestStore(t)))
	for _, name := range []string{"disk-50%", "a%41", "100%25", "two words", "web"} {
		r := httptest.NewRequest("GET", "/api/console/hv1/"+url.PathEscape(name), nil)
		if host, vm := parseConsolePath(r.URL.Path, "/api/console"); host != "hv1" || vm != name {
			t.Errorf("%q is read as host %q, VM %q", name, host, vm)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<title>"+name) {
			t.Errorf("console page of %q: %d", name, w.Code)
		}
	}
}
