package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

func getSnapshots(t *testing.T, virsh string) *httptest.ResponseRecorder {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte("#!/bin/sh\n"+virsh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	w := httptest.NewRecorder()
	handleSnapshotList(w, httptest.NewRequest(http.MethodGet, "/snapshots/web", nil))
	return w
}

func TestSnapshotListKeepsNamesWithSpaces(t *testing.T) {
	// Output of virsh 12.0.0.
	w := getSnapshots(t, `case $1 in snapshot-current) echo "x  2026"; exit ;; esac
cat <<'OUT'
 Name            Creation Time               State           Parent
----------------------------------------------------------------------------
 before update   2026-12-29 00:42:25 -0700   running         
 plain           2026-12-29 00:42:25 +0000   shutoff         before update
 x  2026         2026-12-29 00:42:25 -0700   disk-snapshot   plain

OUT
`)
	var got struct{ Snapshots []models.Snapshot }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	want := []models.Snapshot{
		{Name: "before update", Domain: "web", CreationTime: "2026-12-29 00:42:25 -0700", State: "running"},
		{Name: "plain", Domain: "web", CreationTime: "2026-12-29 00:42:25 +0000", State: "shutoff", Parent: "before update"},
		{Name: "x  2026", Domain: "web", CreationTime: "2026-12-29 00:42:25 -0700", State: "disk-snapshot", Parent: "plain", IsCurrent: true},
	}
	if len(got.Snapshots) != len(want) {
		t.Fatalf("listed %+v", got.Snapshots)
	}
	for i := range want {
		if got.Snapshots[i] != want[i] {
			t.Errorf("snapshot %d: %+v, want %+v", i, got.Snapshots[i], want[i])
		}
	}
}

func TestSnapshotListEmptyAndFailed(t *testing.T) {
	if w := getSnapshots(t, "echo ' Name   Creation Time   State   Parent'\n"); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"snapshots":[]}` {
		t.Errorf("no snapshots: %d %s", w.Code, w.Body)
	}
	if w := getSnapshots(t, "echo 'error: failed to connect to the hypervisor' >&2; exit 1\n"); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "failed to connect") {
		t.Errorf("failed query: %d %s", w.Code, w.Body)
	}
}
