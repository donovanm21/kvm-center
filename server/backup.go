package main

// Backup & restore (v5.27, completeness pass v5.32.20). Exports the
// full persistent store as a signed JSON snapshot inside a tar.gz,
// plus every piece of on-disk security material the control plane
// owns, letting operators capture kvm-center's state for disaster
// recovery or pre-upgrade snapshots.
//
// What the tarball contains:
//
//   manifest.json          — version + timestamp + operator identity +
//                            manifest checksum of each entry below.
//   store.json             — full persistData (hosts, users, VMs, roles,
//                            audit, hypervisor certs, API tokens,
//                            snapshot policies, notifications, etc).
//   tls/server.crt         — server TLS leaf (auto-generated or operator-
//   tls/server.key           supplied).
//   ca/ca.crt              — cluster CA cert (signs every hypervisor
//   ca/ca.key                leaf; retention plan is 10 years).
//   ca/grant-signer.seed   — Ed25519 seed for migration-grant tokens.
//   ca/grant-signer.pub      Public half for verification.
//
// NOT included:
//   .env (Mongo password) — operator chooses to bundle at restore time.
//   Per-agent consumed-grants log — lives on each hypervisor; rebuilds
//     naturally as new migrations land.
//
// Restore is a separate CLI workflow (bootstrap.sh --restore) because
// replacing live state in-process is hazardous: migrations in flight,
// open sessions, etc. See server/docs/backup.md.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// backupPaths carries the on-disk directories the backup wraps. Wired
// from main so the backup handler doesn't hard-code filesystem layout.
// Tier S #11, v5.32.20.
type backupPaths struct {
	TLSCert string // usually /var/lib/kvm-center/tls/server.crt
	TLSKey  string // usually /var/lib/kvm-center/tls/server.key
	CADir   string // usually /var/lib/kvm-center/ca — we bundle the
	// whole directory so future additions (e.g. trust-store bundles)
	// travel automatically.
}

// serverBackupPaths is set by main at startup. Handlers read it when
// the operator triggers a backup.
var serverBackupPaths backupPaths

// backupEntry is one file destined for the tarball. Shared between
// handleBackup and readDirForBackup so they can compose.
type backupEntry struct {
	name string // path inside the tarball
	data []byte
	mode int64
}

// backupManifest travels inside every backup tarball and records what
// the archive contains + when it was made + which kvm-center built it.
// Records feature requirements for offline compatibility inspection; it does
// not enable online restore. The Files map is a SHA-256 checksum per
// entry so a restore tool can verify integrity before applying.
type backupManifest struct {
	FeatureSchemas map[string]int    `json:"feature_schemas,omitempty"`
	Version        string            `json:"version"`
	CreatedAt      time.Time         `json:"created_at"`
	CreatedByID    string            `json:"created_by_id,omitempty"`
	CreatedBy      string            `json:"created_by,omitempty"`
	StoreBytes     int64             `json:"store_bytes"`
	SchemaFormat   string            `json:"schema_format"` // JSONBackend persistData wire format
	Files          map[string]string `json:"files"`         // tarball-path → hex(SHA-256)
}

// ExportSnapshot serialises the in-memory store to JSON bytes. Same
// shape as JSONBackend writes on disk; a dump from here is a
// drop-in replacement for data.json.
//
// Holds the store's lock while it copies the data (v5.41.0) — same race
// closure as Save() — but not while it asks MongoDB.
func (s *Store) ExportSnapshot() ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := s.saveMu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer s.saveMu.Unlock()
	s.mu.RLock()
	unlock := sync.OnceFunc(s.mu.RUnlock)
	defer unlock()
	if s.guestGrowUncertain {
		return nil, fmt.Errorf("guest grow durability uncertain; export refused")
	}
	if len(s.guestUpdateUncertain) > 0 {
		return nil, fmt.Errorf("guest update durability uncertain; export refused")
	}
	if !s.saveGateOpen {
		return nil, fmt.Errorf("snapshot export is blocked until the initial backend load succeeds")
	}
	d := s.persistDataLocked()
	if b, ok := s.backend.(*MongoBackend); ok {
		own, err := d.detach(unlock)
		if err != nil {
			return nil, err
		}
		if own.EntityOverlay, err = b.captureEntityOverlay(ctx, own); err != nil {
			return nil, err
		}
		return json.MarshalIndent(own, "", "  ")
	}
	return json.MarshalIndent(&d, "", "  ")
}

// handleBackup streams a tar.gz of the store JSON + TLS material +
// CA material + manifest. Gated on user.manage at route registration.
var backupDownloadID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func handleBackup(store *Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "GET / POST only")
			return
		}
		// The Settings page requests this in a hidden frame of its own, to read
		// the reason of a refusal; Safari applies the framing rules to
		// downloads too.
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'self'")
		u := userFromRequest(r)
		storeBytes, err := store.ExportSnapshot()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "export snapshot: "+err.Error())
			return
		}

		featureSchemas, err := snapshotFeatureSchemas(storeBytes)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "snapshot schema: "+err.Error())
			return
		}
		entries, err := collectBackupEntries(storeBytes, serverBackupPaths)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "collect backup material: "+err.Error())
			return
		}

		manifest := backupManifest{
			FeatureSchemas: featureSchemas,
			Version:        Version,
			CreatedAt:      time.Now().UTC(),
			StoreBytes:     int64(len(storeBytes)),
			SchemaFormat:   "persistData.v2",
			Files:          make(map[string]string, len(entries)),
		}
		for _, e := range entries {
			sum := sha256.Sum256(e.data)
			manifest.Files[e.name] = hex.EncodeToString(sum[:])
		}
		if u != nil {
			manifest.CreatedByID = u.ID
			manifest.CreatedBy = u.Username
		}
		manBytes, _ := json.MarshalIndent(&manifest, "", "  ")

		filename := fmt.Sprintf("kvm-center-backup-%s.tar.gz",
			manifest.CreatedAt.Format("20060102-150405"))
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		// A page cannot see that a download was accepted, so tell it with a
		// short-lived cookie named after the ID it sent.
		if id := r.URL.Query().Get("download"); backupDownloadID.MatchString(id) {
			http.SetCookie(w, &http.Cookie{Name: "kvmc_backup_" + id, Value: "started", Path: "/", MaxAge: 120, Secure: browserUsesTLS(r), SameSite: http.SameSiteStrictMode})
		}

		gz := gzip.NewWriter(w)
		tw := tar.NewWriter(gz)

		writeTarFile := func(name string, data []byte, mode int64) error {
			h := &tar.Header{
				Name:    name,
				Mode:    mode,
				Size:    int64(len(data)),
				ModTime: manifest.CreatedAt,
			}
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			_, err := tw.Write(data)
			return err
		}
		// Manifest first so a streaming restore tool can read it up front.
		if err := writeTarFile("manifest.json", manBytes, 0o644); err != nil {
			return
		}
		// Then entries in a stable order so the tarball is reproducible
		// for the same input state.
		sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
		for _, e := range entries {
			if err := writeTarFile(e.name, e.data, e.mode); err != nil {
				return
			}
		}

		_ = tw.Close()
		_ = gz.Close()

		actor := ""
		if u != nil {
			actor = u.ID
		}
		audit(store, r, AuditBackupExport, "backup", map[string]string{
			"store_bytes": fmt.Sprintf("%d", manifest.StoreBytes),
			"files":       fmt.Sprintf("%d", len(entries)+1),
			"actor":       actor,
		}, true, "")
	}
}

// collectBackupEntries is shared by downloaded and scheduled backups. A
// configured file that cannot be read is an incomplete backup, not success.
func collectBackupEntries(storeBytes []byte, paths backupPaths) ([]backupEntry, error) {
	entries := []backupEntry{{"store.json", storeBytes, 0o600}}
	for _, file := range []struct {
		src, name string
		mode      int64
	}{
		{paths.TLSCert, "tls/server.crt", 0o644},
		{paths.TLSKey, "tls/server.key", 0o600},
	} {
		if file.src == "" {
			continue
		}
		data, err := os.ReadFile(file.src)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", file.name, err)
		}
		entries = append(entries, backupEntry{file.name, data, file.mode})
	}
	if paths.CADir != "" {
		caEntries, err := readDirForBackup(paths.CADir, "ca/")
		if err != nil {
			return nil, fmt.Errorf("read CA material: %w", err)
		}
		entries = append(entries, caEntries...)
	}
	return entries, nil
}

// readDirForBackup walks dir non-recursively and includes regular files.
// Configured but unreadable or non-regular material fails the backup.
// Dotfiles and subdirectories are not part of the flat CA key layout.
func readDirForBackup(dir, tarPrefix string) ([]backupEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]backupEntry, 0, len(entries))
	for _, ent := range entries {
		nm := ent.Name()
		if ent.IsDir() || len(nm) == 0 || nm[0] == '.' {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", nm)
		}
		b, err := os.ReadFile(filepath.Join(dir, nm))
		if err != nil {
			return nil, err
		}
		mode := int64(info.Mode().Perm())
		if mode == 0 {
			mode = 0o600
		}
		out = append(out, backupEntry{tarPrefix + nm, b, mode})
	}
	return out, nil
}

// Derive capabilities from the exact captured bytes, never a later live read.
func snapshotFeatureSchemas(raw []byte) (map[string]int, error) {
	var d persistData
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	features := map[string]int{}
	if d.GuestGrows != nil {
		features[guestGrowCollection] = d.GuestGrows.Version
	}
	if d.GuestUpdates != nil {
		features[guestUpdateCollection] = d.GuestUpdates.Version
	}
	if d.EntityOverlay != nil {
		// Decoding persistData may upgrade a supported overlay. The manifest
		// describes the original archive bytes, not that upgraded snapshot.
		var wire struct {
			Overlay *entityOverlay `json:"entity_bson_overlay"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			return nil, err
		}
		features["entity_bson_overlay"] = wire.Overlay.Version
	}
	if d.Affinity != nil {
		features["affinity_state"] = d.Affinity.Version
	}
	if d.VMTagState != nil {
		features["vm_tag_state"] = d.VMTagState.Version
	}
	if d.LegacyHistory != nil {
		features["legacy_history_state"] = d.LegacyHistory.Version
	}
	if d.HostHistory != nil {
		features["host_history_state"] = d.HostHistory.Version
	}
	return features, nil
}
