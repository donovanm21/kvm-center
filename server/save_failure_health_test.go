package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fullDiskBackend struct {
	Backend
	full bool
}

func (b *fullDiskBackend) Save(ctx context.Context, d *persistData) error {
	if b.full {
		return errors.New("no space left on device")
	}
	return b.Backend.Save(ctx, d)
}

func TestHealthShowsThatNothingIsSaved(t *testing.T) {
	s := newTestStore(t)
	s.saveWG.Wait()
	disk := &fullDiskBackend{Backend: s.backend}
	s.backend = disk
	problem := func() string {
		for _, p := range computeProblems(s, nil, nil) {
			if p.Source == "database" {
				return p.Severity + " " + p.Summary
			}
		}
		return ""
	}
	s.Save()
	if h := checkDatabase(s); h.Status != healthStatusGreen || problem() != "" {
		t.Fatalf("after a save: %+v, problem %q", h, problem())
	}
	// The browser that saved the tags of a VM is gone.
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.saveCheckedContext(gone); err == nil || problem() != "" {
		t.Fatalf("a cancelled save: error %v, problem %q", err, problem())
	}

	disk.full = true
	s.Save()
	since := s.saveFailing.Load().since
	time.Sleep(time.Millisecond)
	s.Save()
	if h := checkDatabase(s); h.Status != healthStatusAmber || !strings.Contains(h.Headline, "no space left on device") {
		t.Errorf("database: %+v", h)
	}
	if p := problem(); !strings.HasPrefix(p, "red ") || !strings.Contains(p, "no space left on device") || !s.saveFailing.Load().since.Equal(since) {
		t.Errorf("problem %q, since %v, want since %v", p, s.saveFailing.Load().since, since)
	}
	// A restart would lose the changes, and this probe restarts containers.
	forget := func() {
		healthCache.mu.Lock()
		healthCache.value = nil
		healthCache.mu.Unlock()
	}
	forget()
	t.Cleanup(forget)
	w := httptest.NewRecorder()
	handleHealth(s, nil, nil, nil)(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"red"`) {
		t.Errorf("/health: %d %s", w.Code, w.Body)
	}

	disk.full = false
	s.Save()
	if h := checkDatabase(s); h.Status != healthStatusGreen || problem() != "" {
		t.Errorf("after the disk has space again: %+v, problem %q", h, problem())
	}
}
