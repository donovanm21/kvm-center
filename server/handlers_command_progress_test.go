package main

// Tests for the v5.48.1 PR-3a progress endpoint, through the production auth
// middleware and client-certificate policy.

import (
	"net/http"
	"testing"
	"time"

	"kvm-center/internal/models"
)

const progressPath = "/api/agent/command-progress"

func newProgressHarness(t *testing.T) *identityHarness {
	h := newIdentityHarness(t)
	h.s.hub = NewSSEHub()
	h.s.commandLog.Record(&models.CommandLogEntry{
		RequestID: "req_p", Action: "DELETE_SNAPSHOT", HostID: "hv1", Outcome: "pending", SubmittedAt: time.Now(),
	})
	return h
}

func (h *identityHarness) progress() *models.CommandProgressFrame {
	return h.s.commandLog.List(0)[0].LastProgress
}

func TestProgress_AcceptsFrameAndPersists(t *testing.T) {
	h := newProgressHarness(t)
	events := h.s.hub.subscribe("")
	defer h.s.hub.unsubscribe(events)
	st, out := h.postTo(progressPath, h.enrol("hv1"), models.CommandProgressFrame{
		RequestID: "req_p", HostID: "forged", Phase: "commit", ProgressPct: 42, Detail: "qemu-img commit running",
	})
	if st != http.StatusOK {
		t.Fatalf("status = %d %v", st, out)
	}
	got := h.progress()
	if got == nil || got.ProgressPct != 42 || got.Phase != "commit" || got.HostID != "hv1" {
		t.Fatalf("persisted frame = %+v", got)
	}
	select {
	case <-events.ch:
	case <-time.After(time.Second):
		t.Fatal("no event published")
	}
}

func TestProgress_OnlyFromTheCommandsHost(t *testing.T) {
	h := newProgressHarness(t)
	own, other := h.enrol("hv1"), h.enrol("hv2")
	frame := models.CommandProgressFrame{RequestID: "req_p", HostID: "hv1", ProgressPct: 99}
	if st, _ := h.postTo(progressPath, nil, frame); st != http.StatusUnauthorized {
		t.Errorf("no certificate: status %d", st)
	}
	if st, _ := h.postTo(progressPath, other, frame); st != http.StatusForbidden {
		t.Errorf("another host: status %d", st)
	}
	if err := h.s.revokeHypervisorCert("hv1", "test", "lost"); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.postTo(progressPath, own, frame); st != http.StatusUnauthorized {
		t.Errorf("revoked certificate: status %d", st)
	}
	if got := h.progress(); got != nil {
		t.Fatalf("refused frame was stored: %+v", got)
	}
	if polled := h.s.commandLog.List(0)[0].LastPolledAt; !polled.IsZero() {
		t.Fatal("refused frame postponed reconciliation")
	}
}

func TestProgress_PercentClamped(t *testing.T) {
	h := newProgressHarness(t)
	cert := h.enrol("hv1")
	for in, want := range map[int32]int32{-10: 0, 999: 100} {
		if st, _ := h.postTo(progressPath, cert, models.CommandProgressFrame{RequestID: "req_p", ProgressPct: in}); st != http.StatusOK {
			t.Fatalf("status = %d", st)
		}
		if got := h.progress(); got == nil || got.ProgressPct != want {
			t.Fatalf("input %d stored as %+v, want %d", in, got, want)
		}
	}
}

func TestProgress_MissingRequestID(t *testing.T) {
	h := newProgressHarness(t)
	if st, _ := h.postTo(progressPath, h.enrol("hv1"), models.CommandProgressFrame{ProgressPct: 1}); st != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", st)
	}
}

func TestProgress_TerminalEntryNotMutated(t *testing.T) {
	h := newProgressHarness(t)
	h.s.commandLog.Update("req_p", "success", "ok", 200, false)
	if st, _ := h.postTo(progressPath, h.enrol("hv1"), models.CommandProgressFrame{RequestID: "req_p", ProgressPct: 50}); st != http.StatusOK {
		t.Fatalf("status = %d", st)
	}
	if got := h.progress(); got != nil {
		t.Fatalf("terminal row gained a progress frame: %+v", got)
	}
}

func TestProgress_UnknownRequestIDDropsSilently(t *testing.T) {
	h := newProgressHarness(t)
	if st, _ := h.postTo(progressPath, h.enrol("hv1"), models.CommandProgressFrame{RequestID: "req_unknown", ProgressPct: 1}); st != http.StatusOK {
		t.Fatalf("unknown id should still 200 (idempotent), got %d", st)
	}
	if got := h.progress(); got != nil {
		t.Fatalf("unknown id changed another entry: %+v", got)
	}
}
