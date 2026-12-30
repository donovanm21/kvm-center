package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The server takes its data file for a backup to be imported when it starts
// with MongoDB, and stops because the database is not empty.
func TestDatabaseCopyKeepsAwayFromTheDataFile(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	dataFile := filepath.Join(dir, "data.json")
	store := NewStoreWithBackend(NewJSONBackend(filepath.Join(dir, "active.json")), dataFile)
	t.Cleanup(func() { store.saveWG.Wait() })
	for path, want := range map[string]int{
		dataFile:                             http.StatusBadRequest,
		dir + "/./data.json":                 http.StatusBadRequest,
		filepath.Join(link, "data.json"):     http.StatusBadRequest,
		filepath.Join(dir, "data-copy.json"): http.StatusOK,
	} {
		w := httptest.NewRecorder()
		handleDatabaseMigrate(store)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"to":"json","path":"`+path+`"}`)))
		if w.Code != want {
			t.Errorf("copy to %s: %d %s, want %d", path, w.Code, w.Body, want)
		}
	}
	if _, err := os.Stat(dataFile); !os.IsNotExist(err) {
		t.Errorf("the data file was written: %v", err)
	}
}
