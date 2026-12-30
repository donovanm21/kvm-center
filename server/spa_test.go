package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestReloadOfAHostPage(t *testing.T) {
	h := spaHandler(fstest.MapFS{"index.html": {Data: []byte("ui")}})
	for path, want := range map[string]int{
		"/hosts/hv1.example.sh":     http.StatusOK,
		"/hosts/hv1.example.zip":    http.StatusOK,
		"/hosts/hv1.example.sh/vms": http.StatusOK,
		"/m/hosts/hv1.example.sh":   http.StatusOK,
		"/install.sh":               http.StatusNotFound,
		"/hosts.sh":                 http.StatusNotFound,
		"/downloads/hosts/agent.sh": http.StatusNotFound,
		"/dist/kvm-agent.amd64":     http.StatusNotFound,
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
}
