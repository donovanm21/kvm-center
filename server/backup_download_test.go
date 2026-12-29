package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Settings page learns from the cookie that a backup is on its way, so it
// must be set for a backup only, and never under a name the caller made up.
func TestBackupDownloadConfirmation(t *testing.T) {
	s := newTestStore(t)
	dir := t.TempDir()
	old := serverBackupPaths
	t.Cleanup(func() { serverBackupPaths = old })
	id := strings.Repeat("0a", 16)
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		securityHeaders(handleBackup(s)).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/backup"+query, nil))
		return w
	}

	serverBackupPaths = backupPaths{}
	w := get("?download=" + id)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("status %d, headers %v", w.Code, w.Header())
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "kvmc_backup_"+id || cookies[0].Value != "started" || cookies[0].HttpOnly || cookies[0].MaxAge != 120 {
		t.Fatalf("cookies %v", cookies)
	}
	for _, query := range []string{"", "?download=session", "?download=" + id + "x", "?download=%0a" + id} {
		if w := get(query); w.Code != http.StatusOK || len(w.Result().Cookies()) != 0 {
			t.Errorf("%q: status %d, cookies %v", query, w.Code, w.Result().Cookies())
		}
	}

	// Configured material that cannot be read refuses the backup.
	unreadable := filepath.Join(dir, "server.key")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	serverBackupPaths = backupPaths{TLSKey: unreadable}
	w = get("?download=" + id)
	if w.Code != http.StatusInternalServerError || len(w.Result().Cookies()) != 0 {
		t.Fatalf("refusal: status %d, cookies %v", w.Code, w.Result().Cookies())
	}
	if got := w.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Errorf("the page cannot read the refusal: X-Frame-Options %q", got)
	}
}
