package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type FileEntry struct {
	Name     string `json:"name"`
	IsDir    bool   `json:"is_dir"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
}

type BrowseResponse struct {
	Path    string      `json:"path"`
	Entries []FileEntry `json:"entries"`
}

// defaultBrowseRoots is the always-allowed base set. Even on a host
// whose pools haven't been enumerated yet (or where virsh fails) the
// browser still has a safe place to land instead of falling back to
// the filesystem root. These are browsing roots only; appearing under
// one does not establish ownership or authorize VM disk deletion.
var defaultBrowseRoots = []string{
	"/var/lib/libvirt/images",
	"/var/lib/libvirt/boot",
}

// storageBrowseAllowedRoots returns the directories the storage browser
// is confined to: the active libvirt pool target paths (so the jail
// tracks pools as they're created/destroyed) unioned with
// defaultBrowseRoots. All entries are cleaned absolute paths; relative
// or empty pool paths are dropped. The first element is always a
// default root, so it doubles as the fallback when no path is supplied.
func storageBrowseAllowedRoots() []string {
	roots := make([]string, 0, len(defaultBrowseRoots)+4)
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		c := filepath.Clean(p)
		if seen[c] {
			return
		}
		seen[c] = true
		roots = append(roots, c)
	}
	for _, d := range defaultBrowseRoots {
		add(d)
	}
	pools, err := listStoragePools()
	if err != nil {
		log.Printf("storage browser: only the default folders are allowed now: %v", err)
	}
	for _, p := range pools {
		add(p.Path)
	}
	return roots
}

// pathWithinAllowedRoots reports whether path is equal to, or nested
// under, one of roots. The comparison is separator-aware so a sibling
// whose name merely prefix-matches a root (e.g.
// `/var/lib/libvirt/images-evil` vs `/var/lib/libvirt/images`) is NOT
// accepted. The path is filepath.Clean'd first so `..` segments are
// collapsed before the check, defeating traversal that would otherwise
// climb above a root. When the path exists on disk its symlinks are
// resolved too, so a symlink planted inside a root cannot point the
// browser back out of the jail. Roots are resolved as well, because an
// image directory is often itself a link to a data disk. An empty root
// set rejects everything (fail closed).
func pathWithinAllowedRoots(path string, roots []string) bool {
	if path == "" {
		return false
	}
	clean := filepath.Clean(path)
	// Resolve symlinks when the target exists; ignore the error for
	// not-yet-existing paths and fall back to the cleaned form.
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	}
	within := func(root string) bool {
		// Separator-aware containment: root + "/" must prefix clean.
		return clean == root || strings.HasPrefix(clean, root+string(filepath.Separator))
	}
	for _, root := range roots {
		root = filepath.Clean(root)
		if within(root) {
			return true
		}
		if resolved, err := filepath.EvalSymlinks(root); err == nil && within(resolved) {
			return true
		}
	}
	return false
}

func storageError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// handleStorageBrowse lists files in a directory on the hypervisor.
// GET /storage-browse?path=/var/lib/libvirt/images
//
// The path is jailed to the active storage-pool target paths plus a
// default base set (see storageBrowseAllowedRoots). Anything outside
// the jail is rejected with 403 so a caller who reaches the agent
// cannot enumerate the whole filesystem.
func handleStorageBrowse(w http.ResponseWriter, r *http.Request) {
	roots := storageBrowseAllowedRoots()

	dirPath := r.URL.Query().Get("path")
	if dirPath == "" {
		// No path supplied: land on the first allowed root.
		if len(roots) == 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]string{"error": "no storage roots available"})
			return
		}
		dirPath = roots[0]
	}
	dirPath = filepath.Clean(dirPath)

	if !pathWithinAllowedRoots(dirPath, roots) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "path outside allowed storage roots: " + dirPath,
		})
		return
	}

	entries, err := os.ReadDir(dirPath)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": "cannot read directory: " + err.Error()})
		return
	}

	// Initialise as empty (not nil) so JSON serialises to `[]` for an
	// empty directory rather than `null`. Pre-fix the SPA broke
	// rendering on `null` entries because the FileBrowserModal's
	// `browse.data && browse.data.entries.length` truthiness check
	// passed (response object was truthy) and then dereferenced
	// `.length` of `null`.
	files := []FileEntry{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, FileEntry{
			Name:     e.Name(),
			IsDir:    e.IsDir(),
			Size:     info.Size(),
			Modified: info.ModTime().Format(time.RFC3339),
		})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].IsDir != files[j].IsDir {
			return files[i].IsDir
		}
		return strings.ToLower(files[i].Name) < strings.ToLower(files[j].Name)
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(BrowseResponse{Path: dirPath, Entries: files})
}

const (
	maxUploadBytes = 16 << 30 // same as the server's limit for /api/storage/upload

	// Uploads in progress. The leading dot hides them from the browser.
	uploadTempPrefix = ".kvm-center-upload-"
	// The server gives up on an upload after 30 minutes.
	uploadTempMaxAge = time.Hour
)

func uploadNameTaken(name string) string {
	return name + " already exists; delete it first or rename your file"
}

// storeUpload writes src to a temporary file beside destPath and gives it its
// name only once it is complete, so an interrupted upload never leaves a
// partial image. It never replaces a file: the name may be a VM's disk.
func storeUpload(dir, destPath string, src io.Reader) (int64, error) {
	tmp, err := os.CreateTemp(dir, uploadTempPrefix+"*")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	written, err := io.Copy(tmp, src)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, err
	}
	// Claim the name, which fails if it is taken, then rename over the claim.
	// A hard link would do it in one step, but not every pool filesystem has
	// them.
	claim, err := os.OpenFile(destPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	claim.Close()
	if err := os.Rename(tmp.Name(), destPath); err != nil {
		os.Remove(destPath)
		return 0, err
	}
	return written, nil
}

// removeStaleUploads deletes what a killed agent left of earlier uploads.
func removeStaleUploads(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), uploadTempPrefix) {
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > uploadTempMaxAge {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// handleStorageUpload receives a multipart file upload and writes it to the
// target directory, which is jailed exactly like handleStorageBrowse.
// POST /storage-upload?path=/var/lib/libvirt/images
func handleStorageUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}

	dirPath := r.URL.Query().Get("path")
	if dirPath == "" {
		http.Error(w, "path required", http.StatusBadRequest)
		return
	}
	dirPath = filepath.Clean(dirPath)
	if !pathWithinAllowedRoots(dirPath, storageBrowseAllowedRoots()) {
		storageError(w, http.StatusForbidden, "path outside allowed storage roots: "+dirPath)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	parts, err := r.MultipartReader()
	if err != nil {
		storageError(w, http.StatusBadRequest, "parse form: "+err.Error())
		return
	}
	// Read the form as it arrives. Parsing it first would put the whole image
	// in the temp directory, which is often in RAM.
	file, err := parts.NextPart()
	for err == nil && file.FormName() != "file" {
		file, err = parts.NextPart()
	}
	if err != nil {
		storageError(w, http.StatusBadRequest, "file field required")
		return
	}

	destName := filepath.Base(file.FileName())
	destPath := filepath.Join(dirPath, destName)
	if destName == "." || destName == ".." || destName == string(filepath.Separator) {
		storageError(w, http.StatusBadRequest, "invalid filename")
		return
	}
	if info, err := os.Lstat(destPath); err == nil {
		if !info.Mode().IsRegular() {
			storageError(w, http.StatusForbidden, "refusing to write over "+destName+": not a regular file")
			return
		}
		storageError(w, http.StatusConflict, uploadNameTaken(destName))
		return
	}

	removeStaleUploads(dirPath)
	written, err := storeUpload(dirPath, destPath, file)
	if err != nil {
		var tooLarge *http.MaxBytesError
		switch {
		case errors.Is(err, os.ErrExist):
			storageError(w, http.StatusConflict, uploadNameTaken(destName))
		case errors.As(err, &tooLarge):
			storageError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("file is larger than the %d GiB limit", maxUploadBytes>>30))
		default:
			storageError(w, http.StatusInternalServerError, "write failed: "+err.Error())
		}
		return
	}

	log.Printf("storage-upload: %s (%d bytes) → %s", destName, written, destPath)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"name":    destName,
		"path":    destPath,
		"size":    written,
	})
}

// handleStorageDelete removes a file from the hypervisor. The directory
// holding it is jailed exactly like handleStorageBrowse; a symlink there is
// removed itself, never its target.
// DELETE /storage-file?path=/var/lib/libvirt/images/old.iso
func handleStorageDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.Error(w, "DELETE only", http.StatusMethodNotAllowed)
		return
	}

	filePath := filepath.Clean(r.URL.Query().Get("path"))
	if filePath == "" || filePath == "/" || filePath == "." {
		http.Error(w, "path required", http.StatusBadRequest)
		return
	}

	if !pathWithinAllowedRoots(filepath.Dir(filePath), storageBrowseAllowedRoots()) {
		storageError(w, http.StatusForbidden, "path outside allowed storage roots: "+filePath)
		return
	}

	info, err := os.Stat(filePath)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
		return
	}
	if info.IsDir() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "cannot delete directories"})
		return
	}
	if !info.Mode().IsRegular() {
		storageError(w, http.StatusBadRequest, "not a regular file")
		return
	}
	if vm, _, err := diskUser("", filePath); err != nil {
		storageError(w, http.StatusInternalServerError, "cannot check whether a VM uses the file: "+err.Error())
		return
	} else if vm != "" {
		storageError(w, http.StatusConflict, "the VM "+vm+" uses this file")
		return
	}

	if err := os.Remove(filePath); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	log.Printf("storage-delete: %s (%.1f MB)", filePath, float64(info.Size())/(1024*1024))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"success": true,
		"path":    filePath,
		"message": fmt.Sprintf("Deleted %s (%.1f MB)", filepath.Base(filePath), float64(info.Size())/(1024*1024)),
	})
}
