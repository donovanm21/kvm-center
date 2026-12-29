package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func wantOnly(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, ",") != strings.Join(names, ",") {
		t.Fatalf("directory holds %v, want %v", got, names)
	}
}

// The name may be the disk of a running VM.
func TestStorageUploadKeepsExistingFile(t *testing.T) {
	root, _ := storageFixture(t)
	disk := filepath.Join(root, "vm.qcow2")
	writeFixture(t, disk, "existing disk")
	if w := storageUpload(t, root, "vm.qcow2", "new"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already exists") {
		t.Errorf("status %d %s, want a conflict", w.Code, w.Body)
	}
	wantContent(t, disk, "existing disk")
	wantOnly(t, root, "vm.qcow2")
}

// brokenBody is an upload whose connection drops before the end. onDrop runs
// just before that.
type brokenBody struct {
	io.Reader
	onDrop func()
}

func (b brokenBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		b.onDrop()
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

const uploadHead = "--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"new.iso\"\r\n\r\n"

func postUpload(dir string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/storage-upload?path="+url.QueryEscape(dir), body)
	r.Header.Set("Content-Type", "multipart/form-data; boundary=B")
	w := httptest.NewRecorder()
	handleStorageUpload(w, r)
	return w
}

func TestStorageUploadInterrupted(t *testing.T) {
	root, _ := storageFixture(t)
	visible := false
	body := brokenBody{strings.NewReader(uploadHead + strings.Repeat("x", 1<<20)), func() {
		_, err := os.Lstat(filepath.Join(root, "new.iso"))
		visible = err == nil
	}}
	if w := postUpload(root, body); w.Code < 400 {
		t.Errorf("status %d %s", w.Code, w.Body)
	}
	if visible {
		t.Error("a partial file was visible under its final name")
	}
	wantOnly(t, root)
}

// A file that takes the name during the transfer is not replaced either.
func TestStorageUploadLosesNameRace(t *testing.T) {
	root, _ := storageFixture(t)
	target := filepath.Join(root, "new.iso")
	tail := &hookReader{strings.NewReader("data\r\n--B--\r\n"), func() { writeFixture(t, target, "someone else's") }}
	if w := postUpload(root, io.MultiReader(strings.NewReader(uploadHead), tail)); w.Code != http.StatusConflict {
		t.Errorf("status %d %s, want 409", w.Code, w.Body)
	}
	wantContent(t, target, "someone else's")
	wantOnly(t, root, "new.iso")
}

type hookReader struct {
	io.Reader
	before func()
}

func (h *hookReader) Read(p []byte) (int, error) {
	if h.before != nil {
		h.before()
		h.before = nil
	}
	return h.Reader.Read(p)
}

func TestStorageUploadResult(t *testing.T) {
	root, _ := storageFixture(t)
	// Left behind by an agent that was killed during an upload.
	stale, active := filepath.Join(root, uploadTempPrefix+"stale"), filepath.Join(root, uploadTempPrefix+"active")
	writeFixture(t, stale, "x")
	writeFixture(t, active, "x")
	old := time.Now().Add(-2 * uploadTempMaxAge)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if w := storageUpload(t, root, "good.iso", "data"); w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(`"size":4`)) {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	wantContent(t, filepath.Join(root, "good.iso"), "data")
	info, err := os.Stat(filepath.Join(root, "good.iso"))
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, %v; want 0644 so QEMU can read it", info.Mode(), err)
	}
	wantOnly(t, root, filepath.Base(active), "good.iso")
	if w := postUpload(root, strings.NewReader("--B\r\nContent-Disposition: form-data; name=\"other\"\r\n\r\nx\r\n--B--\r\n")); w.Code != http.StatusBadRequest {
		t.Fatalf("no file field: status %d", w.Code)
	}
}
