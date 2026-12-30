package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/backupcrypt"
	"kvm-center/internal/models"
)

func TestNextBackup(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for name, c := range map[string]struct {
		sc   models.BackupSchedule
		next string // empty: now
	}{
		"new":                       {models.BackupSchedule{EveryHours: 24}, ""},
		"every day":                 {models.BackupSchedule{EveryHours: 24, LastRunAt: at("2026-03-01T03:00:00Z")}, "2026-03-02T03:00:00Z"},
		"cron is in UTC":            {models.BackupSchedule{CronExpr: "0 3 * * *", LastRunAt: at("2026-03-01T08:00:00+05:00")}, "2026-03-02T03:00:00Z"},
		"failed":                    {models.BackupSchedule{EveryHours: 24, LastRunErr: "x", LastRunAt: at("2026-03-01T03:00:00Z")}, "2026-03-01T04:00:00Z"},
		"failed, cron comes first":  {models.BackupSchedule{CronExpr: "*/15 * * * *", LastRunErr: "x", LastRunAt: at("2026-03-01T03:00:00Z")}, "2026-03-01T03:15:00Z"},
		"failed on a monthly basis": {models.BackupSchedule{CronExpr: "0 3 1 * *", LastRunErr: "x", LastRunAt: at("2026-03-01T03:00:00Z")}, "2026-03-01T04:00:00Z"},
	} {
		next, err := nextBackup(&c.sc)
		if err != nil {
			t.Fatal(err)
		}
		if c.next == "" {
			if !next.IsZero() {
				t.Errorf("%s: %s", name, next)
			}
			continue
		}
		if !next.Equal(at(c.next)) || next.Location() != time.UTC {
			t.Errorf("%s: next is %s, want %s", name, next, c.next)
		}
		// Hours are counted from tick to tick, which is not exact. A cron
		// expression names a time, and nothing may run before it.
		cron := c.sc.CronExpr != ""
		for now, want := range map[time.Time]bool{next.Add(-backupSchedulerTick): false, next.Add(-time.Millisecond): !cron, next: true} {
			if due, err := backupIsDue(&c.sc, now); err != nil || due != want {
				t.Errorf("%s: due at %s is %v, %v", name, now, due, err)
			}
		}
	}
	if due, _ := backupIsDue(&models.BackupSchedule{}, time.Now()); due {
		t.Error("a schedule without an interval is due")
	}
}

func TestFailedBackupIsAProblemUntilOneWorks(t *testing.T) {
	store := newTestStore(t)
	dir := t.TempDir()
	blocked := filepath.Join(dir, "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reported := func() string {
		for _, p := range computeProblems(store, nil, nil) {
			if p.Source == "backup" {
				return p.Severity + " " + p.Summary
			}
		}
		return ""
	}
	store.SetBackupSchedule(&models.BackupSchedule{Enabled: true, EveryHours: 24, DestPath: filepath.Join(blocked, "x"), EncryptionPassphrase: "secret"})
	store.runBackupSchedulerTick()
	sc := store.GetBackupSchedule()
	if got := reported(); !strings.HasPrefix(got, "red ") || sc.LastRunErr == "" || !strings.Contains(got, sc.LastRunErr) {
		t.Fatalf("health says %q, the run %q", got, sc.LastRunErr)
	}
	if wait := sc.NextRunAt.Sub(sc.LastRunAt); wait != time.Hour {
		t.Fatalf("tries again after %s", wait)
	}

	// The destination is back. An hour later the backup is made.
	sc.DestPath, sc.LastRunAt = dir, sc.LastRunAt.Add(-time.Hour)
	store.SetBackupSchedule(sc)
	store.runBackupSchedulerTick()
	if got := reported(); got != "" {
		t.Fatalf("health still says %q", got)
	}

	// What it wrote can be opened.
	files, _ := filepath.Glob(filepath.Join(dir, "*.tar.gz.enc"))
	if len(files) != 1 {
		t.Fatalf("backups: %v", files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	plain, err := backupcrypt.Decrypt(data, "secret")
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	if h, err := tar.NewReader(gz).Next(); err != nil || h.Name != "manifest.json" {
		t.Fatalf("first file %+v, %v", h, err)
	}
}

func TestSavedScheduleShowsNextRunAndNotThePassphrase(t *testing.T) {
	store := newTestStore(t)
	last := time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)
	store.SetBackupSchedule(&models.BackupSchedule{Enabled: true, EveryHours: 24, DestPath: "/b", EncryptionPassphrase: "stored-secret", LastRunAt: last})
	w := httptest.NewRecorder()
	handleBackupSchedulePut(store)(w, httptest.NewRequest(http.MethodPut, "/api/admin/backup/schedule",
		strings.NewReader(`{"enabled":true,"every_hours":48,"dest_path":"/b"}`)))
	body := w.Body.String()
	if w.Code != http.StatusOK || strings.Contains(body, "stored-secret") || !strings.Contains(body, `"has_passphrase":true`) {
		t.Fatalf("status %d: %s", w.Code, body)
	}
	if got := store.GetBackupSchedule(); got.EncryptionPassphrase != "stored-secret" || !got.NextRunAt.Equal(last.Add(48*time.Hour)) {
		t.Fatalf("stored passphrase kept: %v, next run %s", got.EncryptionPassphrase == "stored-secret", got.NextRunAt)
	}
}

// The backup ignores such a passphrase, but the page said that one is set.
func TestBlankBackupPassphrase(t *testing.T) {
	store := newTestStore(t)
	put := func(passphrase string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleBackupSchedulePut(store)(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"encryption_passphrase":"`+passphrase+`"}`)))
		return w
	}
	if w := put("   "); w.Code != http.StatusBadRequest || store.GetBackupSchedule() != nil {
		t.Errorf("a blank passphrase: %d %s", w.Code, w.Body)
	}
	if w := put(" correct horse "); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"has_passphrase":true`) {
		t.Errorf("a passphrase: %d %s", w.Code, w.Body)
	}
	if backupScheduleView(&models.BackupSchedule{EncryptionPassphrase: "   "}).HasPassphrase {
		t.Error("a blank passphrase from before is shown as configured")
	}
}
