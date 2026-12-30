package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

// One host must not be able to use all memory of the server.
func TestAgentAnswerHasALimit(t *testing.T) {
	size := int64(maxAgentAnswer)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(w, zeros{}, size)
	}))
	defer agent.Close()
	client := newTestStore(t).newAgentClient("hv-1", time.Minute)
	read := func() (int64, error) {
		resp, err := client.Get(agent.URL + "/storage")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return io.Copy(io.Discard, resp.Body)
	}
	if n, err := read(); err != nil || n != maxAgentAnswer {
		t.Errorf("the largest answer: %d bytes, %v", n, err)
	}
	size = 4 * maxAgentAnswer
	if n, err := read(); err == nil || n != maxAgentAnswer || !strings.Contains(err.Error(), "32 MiB") {
		t.Errorf("an endless answer: %d bytes, %v", n, err)
	}
}

func TestAgentTextIsShortenedForTheLogs(t *testing.T) {
	s := newTestStore(t)
	long := strings.Repeat("é", 1<<20)
	short := func(what, text string) {
		t.Helper()
		if len(text) > 17<<10 || !strings.HasPrefix(text, "éé") || !strings.HasSuffix(text, "é…") {
			t.Errorf("%s keeps %d bytes", what, len(text))
		}
	}
	s.AddAuditEvent(&models.AuditEvent{Action: AuditHostUpdateAgent, Error: long})
	s.mu.RLock()
	short("the audit log", s.audit[0].Error)
	s.mu.RUnlock()

	entry := func(id string) string {
		for _, e := range s.commandLog.List(0) {
			if e.RequestID == id {
				return e.Message
			}
		}
		return ""
	}
	s.commandLog.Record(&models.CommandLogEntry{RequestID: "a", Outcome: "failed", Message: long})
	short("a recorded task", entry("a"))
	s.commandLog.Record(&models.CommandLogEntry{RequestID: "b", Outcome: "pending"})
	s.commandLog.MarkPending("b", time.Now(), long)
	short("a pending command", entry("b"))
	s.commandLog.Update("b", "failed", long, 500, false)
	short("a finished command", entry("b"))

	rec := &models.MigrationRecord{ID: "m", Status: "running"}
	s.UpdateMigrationProgress(rec, "copy", 5, long)
	short("a running migration", rec.Detail)
	s.FinalizeMigration(rec, "failed", long)
	short("a failed migration", rec.Error)

	if storedText("Domain is already active") != "Domain is already active" {
		t.Error("an ordinary message was changed")
	}
}
