package main

import (
	"bytes"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// A slow line must not run into the time limit that is meant for JSON.
func TestDownloadAgentOverASlowLine(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	httpClient = &http.Client{Timeout: 100 * time.Millisecond}

	half := bytes.Repeat([]byte("x"), 1<<16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(half)
		w.(http.Flusher).Flush()
		time.Sleep(400 * time.Millisecond)
		w.Write(half)
	}))
	defer srv.Close()

	path, size, digest, err := downloadAgent(srv.URL, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := append(bytes.Clone(half), half...)
	sum := sha256.Sum256(want)
	if got, _ := os.ReadFile(path); !bytes.Equal(got, want) || size != int64(len(want)) || !bytes.Equal(digest, sum[:]) {
		t.Fatalf("stored %d of %d bytes, size %d, digest %x", len(got), len(want), size, digest)
	}
}

func TestDownloadAgentLeavesNothingAfterAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("cut off"))
	}))
	defer srv.Close()
	for _, path := range []string{"/missing", "/cut"} {
		dir := t.TempDir()
		if _, _, _, err := downloadAgent(srv.URL+path, dir); err == nil {
			t.Errorf("%s: no error", path)
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%s: left %v", path, left)
		}
	}
}
