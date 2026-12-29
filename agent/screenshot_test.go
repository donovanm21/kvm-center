package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestScreenshotVMNames(t *testing.T) {
	dir := t.TempDir()
	// Writes a picture only for a VM that the stand-in knows.
	virsh := `#!/bin/sh
[ "$1 $2 $4" = "screenshot --file --" ] || exit 1
case $5 in web|web.example.com|a..b) printf '\211PNG' >"$3" ;; *) exit 1 ;; esac
`
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(virsh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for name, want := range map[string]int{
		"web": http.StatusOK, "web.example.com": http.StatusOK, "a..b": http.StatusOK,
		"unknown": http.StatusNoContent, "": http.StatusBadRequest, "a/b": http.StatusBadRequest,
	} {
		w := httptest.NewRecorder()
		handleVMScreenshot(w, httptest.NewRequest(http.MethodGet, "/screenshot/"+name, nil))
		if w.Code != want {
			t.Errorf("%q: status %d, want %d (%s)", name, w.Code, want, w.Body)
		}
	}
}
