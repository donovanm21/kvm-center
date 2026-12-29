package main

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// storageFixture points the storage browser at one temporary root and returns
// it with a sibling directory that is outside every root. The host has no VMs.
func storageFixture(t *testing.T) (root, outside string) {
	t.Helper()
	base := t.TempDir()
	root, outside = filepath.Join(base, "pool"), filepath.Join(base, "outside")
	for _, d := range []string{root, outside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	previous := defaultBrowseRoots
	defaultBrowseRoots = []string{root}
	t.Cleanup(func() { defaultBrowseRoots = previous })
	virshAnswers(t, `"list --all --name") echo ;;`)
	return root, outside
}

func storageUpload(t *testing.T, dir, name, content string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	part.Write([]byte(content))
	form.Close()
	r := httptest.NewRequest(http.MethodPost, "/storage-upload?path="+url.QueryEscape(dir), &body)
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	handleStorageUpload(w, r)
	return w
}

func storageDelete(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handleStorageDelete(w, httptest.NewRequest(http.MethodDelete, "/storage-file?path="+url.QueryEscape(path), nil))
	return w
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
	}
}

func TestStorageUploadConfinedToRoots(t *testing.T) {
	root, outside := storageFixture(t)
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{outside, root + "/../outside", root + "/escape", root + "-evil", "", "relative"} {
		if w := storageUpload(t, dir, "new.iso", "x"); w.Code < 400 {
			t.Errorf("upload to %q: status %d, want a refusal", dir, w.Code)
		}
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Fatalf("upload wrote outside the roots: %v", left)
	}

	// A link inside the root must not redirect the write, whether or not its
	// target exists yet.
	writeFixture(t, filepath.Join(outside, "victim"), "original")
	for link, target := range map[string]string{"live": "victim", "dangling": "created"} {
		if err := os.Symlink(filepath.Join(outside, target), filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
		if w := storageUpload(t, root, link, "x"); w.Code != http.StatusForbidden {
			t.Errorf("upload through link %q: status %d, want 403", link, w.Code)
		}
	}
	wantContent(t, filepath.Join(outside, "victim"), "original")
	if _, err := os.Lstat(filepath.Join(outside, "created")); !os.IsNotExist(err) {
		t.Fatalf("upload created a file through a dangling link: %v", err)
	}

	if w := storageUpload(t, root, "good.iso", "data"); w.Code != http.StatusOK {
		t.Fatalf("upload into the root: status %d %s", w.Code, w.Body)
	}
	wantContent(t, filepath.Join(root, "good.iso"), "data")
}

func TestStorageDeleteConfinedToRoots(t *testing.T) {
	root, outside := storageFixture(t)
	victim := filepath.Join(outside, "victim")
	writeFixture(t, victim, "original")
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{victim, root + "/../outside/victim", root + "/escape/victim", outside + "/missing"} {
		if w := storageDelete(path); w.Code != http.StatusForbidden {
			t.Errorf("delete %q: status %d, want 403", path, w.Code)
		}
	}
	wantContent(t, victim, "original")

	// Deleting a link inside the root removes the link, not its target.
	link := filepath.Join(root, "link.iso")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if w := storageDelete(link); w.Code != http.StatusOK {
		t.Fatalf("delete link: status %d %s", w.Code, w.Body)
	}
	wantContent(t, victim, "original")

	good := filepath.Join(root, "old.iso")
	writeFixture(t, good, "x")
	if w := storageDelete(good); w.Code != http.StatusOK {
		t.Fatalf("delete inside the root: status %d %s", w.Code, w.Body)
	}
	if _, err := os.Lstat(good); !os.IsNotExist(err) {
		t.Fatalf("file still present: %v", err)
	}
	if w := storageDelete(root); w.Code < 400 {
		t.Fatalf("delete of the root itself: status %d", w.Code)
	}
}

// Many hosts keep images on a data disk and link the libvirt directory to it.
func TestStorageRootMayBeASymlink(t *testing.T) {
	real, base := storageFixture(t)
	root := filepath.Join(base, "images")
	if err := os.Symlink(real, root); err != nil {
		t.Fatal(err)
	}
	defaultBrowseRoots = []string{root}

	if w := storageUpload(t, root, "a.iso", "data"); w.Code != http.StatusOK {
		t.Fatalf("upload: status %d %s", w.Code, w.Body)
	}
	w := httptest.NewRecorder()
	handleStorageBrowse(w, httptest.NewRequest(http.MethodGet, "/storage-browse?path="+url.QueryEscape(root), nil))
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte("a.iso")) {
		t.Fatalf("browse: status %d %s", w.Code, w.Body)
	}
	if w := storageDelete(filepath.Join(root, "a.iso")); w.Code != http.StatusOK {
		t.Fatalf("delete: status %d %s", w.Code, w.Body)
	}
}
