package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/agentauth"
	"kvm-center/internal/models"
)

func storeWithAgent(t *testing.T, answer http.HandlerFunc) *Store {
	t.Helper()
	agent := httptest.NewServer(answer)
	t.Cleanup(agent.Close)
	ip, port, _ := net.SplitHostPort(strings.TrimPrefix(agent.URL, "http://"))
	agentPort, _ := strconv.Atoi(port)
	s := newTestStore(t)
	s.GetOrCreateConsoleSecret()
	s.mu.Lock()
	s.hosts["hv1"] = &models.Host{ID: "hv1", IP: ip, AgentPort: agentPort, LastSeen: time.Now()}
	s.mu.Unlock()
	return s
}

// The way to an agent is not encrypted. What comes back must not make the
// server sign a request that nobody asked for.
func TestServerDoesNotFollowRedirectsOfAgents(t *testing.T) {
	const asked, other = "/storage-file?path=%2Fimages%2Fold.iso", "/storage-file?path=%2Fimages%2Fdb.qcow2"
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var s *Store
		s = storeWithAgent(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RequestURI() == asked {
				http.Redirect(w, r, other, status)
				return
			}
			err := agentauth.VerifyRequest(s.agentSigningSecret(), "hv1", r.Method, r.URL.RequestURI(), r.Header.Get(agentauth.HeaderRequest),
				r.Header.Get(agentauth.HeaderExp), r.Header.Get(agentauth.HeaderNonce), r.Header.Get(agentauth.HeaderBody), time.Now())
			t.Errorf("%d: the server sent %s %s, signature: %v", status, r.Method, r.URL.RequestURI(), err)
		})
		w := httptest.NewRecorder()
		handleStorageDelete(s)(w, httptest.NewRequest("DELETE", "/api/storage/file?host=hv1&path=%2Fimages%2Fold.iso", nil))
		if w.Code != http.StatusBadGateway {
			t.Errorf("%d: the client got %d %s", status, w.Code, w.Body)
		}
	}
}

// The page of a screenshot belongs to the origin of the web UI, so an agent
// must not be able to put a document or a script there.
func TestScreenshotIsOnlyAnImage(t *testing.T) {
	const evil = "<script>alert(1)</script>"
	for _, c := range []struct {
		status    int
		kind      string
		want      int
		wantImage bool
	}{
		{200, "image/png", 200, true},
		{200, "text/html", 502, false},
		{200, "text/javascript", 502, false},
		{200, "image/svg+xml", 502, false},
		{200, "", 502, false},
		{404, "text/html; charset=utf-8", 404, false},
		{204, "", 204, false},
	} {
		s := storeWithAgent(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Content-Type"] = []string{c.kind}
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(evil))
		})
		w := httptest.NewRecorder()
		handleVMScreenshot(s)(w, httptest.NewRequest("GET", "/api/vms/screenshot?host=hv1&vm=web", nil))
		kind := w.Header().Get("Content-Type")
		if w.Code != c.want || (kind == "image/png") != c.wantImage || !c.wantImage && kind != "application/json" && (c.status != 204 || kind != "") {
			t.Errorf("agent %d %q: the browser got %d %q %s", c.status, c.kind, w.Code, kind, w.Body)
		}
	}
}
