package main

// Periodic backup scheduler (v5.43.0). The backup endpoint and CLI
// have shipped since v5.27 / v5.32.20; this layer ties them to a
// recurring tick so operators don't have to wire their own cron.
//
// Model: a single in-process goroutine wakes once a minute, asks
// the store whether a backup is due, runs `ExportSnapshot` against
// `DestPath`, rotates older files past `RetainCount`, and updates
// the schedule's `LastRunAt` / `LastRunErr` fields. Schedule lives
// in persistData so it survives restarts; defaults to disabled.
//
// v5.45.0 added cron expressions + per-tarball AES-GCM encryption.
// S3 / remote storage still deferred — local + scheduled is the
// 80 % case for homelab + small-team deployments.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"kvm-center/internal/backupcrypt"
	"kvm-center/internal/models"
)

const (
	backupSchedulerTick = 1 * time.Minute
	// backupRetryAfter is how long a failed run waits, if the schedule does
	// not come first. Otherwise a short problem costs the backup of that day.
	backupRetryAfter = 1 * time.Hour
)

// cronParser is the standard 5-field parser (no seconds).
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// GetBackupSchedule returns a copy of the current schedule, or nil
// if not configured.
func (s *Store) GetBackupSchedule() *models.BackupSchedule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.backupSchedule == nil {
		return nil
	}
	cp := *s.backupSchedule
	return &cp
}

// SetBackupSchedule replaces the schedule. Validation lives in the
// handler. Triggers an AsyncSave so the change survives a restart.
func (s *Store) SetBackupSchedule(sc *models.BackupSchedule) {
	if sc != nil {
		stored := *sc // the caller goes on reading its own
		sc = &stored
	}
	s.mu.Lock()
	s.backupSchedule = sc
	s.mu.Unlock()
	s.AsyncSave()
}

// recordBackupRun stamps the most recent run's outcome. Caller
// supplies the size + error; we update timestamps + persist.
func (s *Store) recordBackupRun(t time.Time, size int64, err error) {
	s.mu.Lock()
	if s.backupSchedule != nil {
		s.backupSchedule.LastRunAt = t.UTC()
		s.backupSchedule.LastRunSize = size
		if err != nil {
			s.backupSchedule.LastRunErr = err.Error()
		} else {
			s.backupSchedule.LastRunErr = ""
		}
		s.backupSchedule.NextRunAt, _ = nextBackup(s.backupSchedule)
	}
	s.mu.Unlock()
	s.AsyncSave()
}

// nextBackup is when the schedule runs next, in UTC, also for cron
// expressions. The zero time means now: a new schedule runs at once, so that
// the operator sees whether it works.
func nextBackup(sc *models.BackupSchedule) (time.Time, error) {
	last := sc.LastRunAt.UTC()
	next := last.Add(time.Duration(sc.EveryHours) * time.Hour)
	if expr := strings.TrimSpace(sc.CronExpr); expr != "" {
		sched, err := cronParser.Parse(expr)
		if err != nil {
			return time.Time{}, fmt.Errorf("cron_expr parse: %w", err)
		}
		next = sched.Next(last)
	}
	if sc.LastRunAt.IsZero() {
		return time.Time{}, nil
	}
	if retry := last.Add(backupRetryAfter); sc.LastRunErr != "" && retry.Before(next) {
		next = retry
	}
	return next, nil
}

// backupIsDue decides whether the scheduler should run now. An invalid
// schedule reports err, so that the operator sees it in last_run_err.
func backupIsDue(sc *models.BackupSchedule, now time.Time) (bool, error) {
	if sc == nil || strings.TrimSpace(sc.CronExpr) == "" && sc.EveryHours <= 0 {
		return false, nil
	}
	next, err := nextBackup(sc)
	if strings.TrimSpace(sc.CronExpr) == "" {
		// See policyIsDue. Not for a cron expression: a run before its time
		// would be followed by the one at that time.
		now = now.Add(backupSchedulerTick / 2)
	}
	return err == nil && !next.After(now), err
}

// startBackupScheduler launches the once-a-minute tick. Honours
// the supplied context — when it's cancelled the goroutine exits
// promptly so no tick fires during shutdown.
func (s *Store) startBackupScheduler(ctx context.Context) {
	s.goWork("backup_scheduler", func() {
		t := time.NewTicker(backupSchedulerTick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.runBackupSchedulerTick()
			}
		}
	})
}

func (s *Store) runBackupSchedulerTick() {
	sc := s.GetBackupSchedule()
	if sc == nil || !sc.Enabled {
		return
	}
	if sc.DestPath == "" {
		return
	}
	due, err := backupIsDue(sc, time.Now().UTC())
	if err != nil {
		// Surface invalid cron expressions on the persisted state so
		// the operator sees them in the UI's last-run-error field.
		log.Printf("backup-scheduler: invalid schedule: %v", err)
		s.recordBackupRun(time.Now().UTC(), 0, err)
		return
	}
	if !due {
		return
	}
	now := time.Now().UTC()
	size, err := s.runScheduledBackup(sc, now)
	if err != nil {
		log.Printf("backup-scheduler: run failed: %v", err)
	} else {
		log.Printf("backup-scheduler: wrote %d bytes to %s", size, sc.DestPath)
	}
	s.recordBackupRun(now, size, err)
	if err == nil && sc.RetainCount > 0 {
		if pruneErr := pruneScheduledBackups(sc.DestPath, sc.RetainCount); pruneErr != nil {
			log.Printf("backup-scheduler: rotation failed: %v", pruneErr)
		}
	}
	auditSystem(s, AuditBackupExport, "backup", map[string]string{
		"trigger":     "scheduled",
		"dest":        sc.DestPath,
		"bytes":       fmt.Sprintf("%d", size),
		"every_hours": fmt.Sprintf("%d", sc.EveryHours),
	}, err == nil, errMsg(err))
}

// runScheduledBackup writes one tarball to DestPath. Returns size
// in bytes on success.
func (s *Store) runScheduledBackup(sc *models.BackupSchedule, ts time.Time) (int64, error) {
	if err := os.MkdirAll(sc.DestPath, 0o700); err != nil {
		return 0, fmt.Errorf("dest mkdir: %w", err)
	}
	storeBytes, err := s.ExportSnapshot()
	if err != nil {
		return 0, fmt.Errorf("export: %w", err)
	}
	featureSchemas, err := snapshotFeatureSchemas(storeBytes)
	if err != nil {
		return 0, fmt.Errorf("snapshot schema: %w", err)
	}
	entries, err := collectBackupEntries(storeBytes, serverBackupPaths)
	if err != nil {
		return 0, fmt.Errorf("collect backup material: %w", err)
	}
	manifest := backupManifest{
		FeatureSchemas: featureSchemas,
		Version:        Version,
		CreatedAt:      ts,
		StoreBytes:     int64(len(storeBytes)),
		SchemaFormat:   "persistData.v2",
		Files:          make(map[string]string, len(entries)),
		CreatedBy:      "scheduler",
	}
	for _, e := range entries {
		sum := sha256.Sum256(e.data)
		manifest.Files[e.name] = hex.EncodeToString(sum[:])
	}
	manBytes, _ := json.MarshalIndent(&manifest, "", "  ")

	// `kvmctl backup decrypt` opens an encrypted one.
	suffix := ".tar.gz"
	encrypted := strings.TrimSpace(sc.EncryptionPassphrase) != ""
	if encrypted {
		suffix = ".tar.gz.enc"
	}
	filename := fmt.Sprintf("kvm-center-backup-%s%s", ts.Format("20060102-150405"), suffix)
	full := filepath.Join(sc.DestPath, filename)
	// Create an exclusive private sibling, rather than following or reusing
	// a predictable .tmp path left behind by another process.
	out, err := os.CreateTemp(sc.DestPath, "."+filename+".*.tmp")
	if err != nil {
		return 0, fmt.Errorf("create tarball: %w", err)
	}
	tmp := out.Name()
	defer os.Remove(tmp) // No-op after a successful rename.
	if err := out.Chmod(0o600); err != nil {
		out.Close()
		return 0, fmt.Errorf("set backup permissions: %w", err)
	}
	// When encrypting, build the tarball into a memory buffer first
	// (kilobytes — same size class as backup.go's existing flow) so
	// we can wrap it under AES-GCM in one pass. Plain path streams
	// straight to disk.
	var sink io.Writer = out
	var encBuf *backupEncWriter
	if encrypted {
		encBuf = &backupEncWriter{}
		sink = encBuf
	}
	gz := gzip.NewWriter(sink)
	tw := tar.NewWriter(gz)
	writeTarFile := func(name string, data []byte, mode int64) error {
		h := &tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: ts}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := writeTarFile("manifest.json", manBytes, 0o644); err != nil {
		out.Close()
		os.Remove(tmp)
		return 0, fmt.Errorf("write manifest: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	for _, e := range entries {
		if err := writeTarFile(e.name, e.data, e.mode); err != nil {
			out.Close()
			os.Remove(tmp)
			return 0, fmt.Errorf("write %s: %w", e.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		out.Close()
		os.Remove(tmp)
		return 0, fmt.Errorf("close tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		out.Close()
		os.Remove(tmp)
		return 0, fmt.Errorf("close gz: %w", err)
	}
	// Encrypted path: wrap the buffered tarball (see package backupcrypt).
	if encrypted {
		envelope, encErr := backupcrypt.Encrypt(encBuf.buf, sc.EncryptionPassphrase)
		if encErr != nil {
			out.Close()
			os.Remove(tmp)
			return 0, fmt.Errorf("encrypt: %w", encErr)
		}
		if _, werr := out.Write(envelope); werr != nil {
			out.Close()
			os.Remove(tmp)
			return 0, fmt.Errorf("write envelope: %w", werr)
		}
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmp)
		return 0, fmt.Errorf("sync backup: %w", err)
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return 0, fmt.Errorf("close file: %w", err)
	}
	if err := os.Rename(tmp, full); err != nil {
		os.Remove(tmp)
		return 0, fmt.Errorf("rename: %w", err)
	}
	if err := syncDirectory(sc.DestPath); err != nil {
		return 0, fmt.Errorf("sync backup directory: %w", err)
	}
	st, _ := os.Stat(full)
	if st != nil {
		return st.Size(), nil
	}
	return 0, nil
}

// pruneScheduledBackups keeps the newest `keep` generated archives,
// counting plaintext and encrypted files together. Unrelated paths,
// unfinished temporary files, directories, and symlinks are left alone.
func pruneScheduledBackups(dir string, keep int) error {
	if keep <= 0 {
		return nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type bf struct {
		path    string
		modTime time.Time
	}
	var files []bf
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		if !isScheduledBackupFilename(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, bf{filepath.Join(dir, e.Name()), info.ModTime()})
	}
	if len(files) <= keep {
		return nil
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].modTime.Equal(files[j].modTime) {
			return files[i].path > files[j].path
		}
		return files[i].modTime.After(files[j].modTime)
	})
	for _, f := range files[keep:] {
		if err := os.Remove(f.path); err != nil {
			log.Printf("backup-scheduler: prune %s: %v", f.path, err)
		}
	}
	return nil
}

// Match only the exact timestamped filenames generated above. A broad
// prefix/suffix match could delete an unrelated operator-created archive.
func isScheduledBackupFilename(name string) bool {
	const prefix = "kvm-center-backup-"
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	stamp := strings.TrimPrefix(name, prefix)
	switch {
	case strings.HasSuffix(stamp, ".tar.gz.enc"):
		stamp = strings.TrimSuffix(stamp, ".tar.gz.enc")
	case strings.HasSuffix(stamp, ".tar.gz"):
		stamp = strings.TrimSuffix(stamp, ".tar.gz")
	default:
		return false
	}
	const layout = "20060102-150405"
	if len(stamp) != len(layout) {
		return false
	}
	ts, err := time.Parse(layout, stamp)
	return err == nil && ts.Format(layout) == stamp
}

func errMsg(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// backupEncWriter buffers a tarball in memory so the scheduler can
// wrap it in one AES-GCM pass after gzip + tar are closed. Sized
// for the typical backup (kilobytes); a giant store grows the
// buffer, which is fine — the tarball already lives in memory in
// `entries` for the manifest hashing.
type backupEncWriter struct {
	buf []byte
}

func (w *backupEncWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	return len(p), nil
}
