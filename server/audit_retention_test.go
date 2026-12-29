package main

import (
	"fmt"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// Anyone can fail to sign in as often as they like. That must not remove what
// users did from the log.
func TestFailedSignInsDoNotPushOutTheAuditLog(t *testing.T) {
	s := NewStore(t.TempDir() + "/data.json")
	at := time.Now().Add(-time.Hour).UTC()
	event := func(i int, actor, action string, success bool) *models.AuditEvent {
		return &models.AuditEvent{ID: fmt.Sprintf("%s-%d", action, i), At: at.Add(time.Duration(i) * time.Millisecond), ActorID: actor, Action: action, Success: success}
	}
	for i := range auditRetentionMax { // a full log, half of it from strangers
		if i%2 == 0 {
			s.audit = append(s.audit, event(i, "u1", "vm.delete", true))
		} else {
			s.audit = append(s.audit, event(i, "", AuditLogin, false))
		}
	}
	count := func() (users, strangers int) {
		for _, ev := range s.audit {
			if ev.ActorID != "" {
				users++
			} else {
				strangers++
			}
		}
		return
	}
	for i := range 200 {
		s.AddAuditEvent(event(auditRetentionMax+i, "", AuditLogin, false))
	}
	if users, strangers := count(); users != auditRetentionMax/2 || strangers != auditRetentionMax/2 {
		t.Fatalf("after 200 failed sign-ins the log has %d events of users and %d others", users, strangers)
	}
	if s.audit[len(s.audit)-1].ID != fmt.Sprintf("%s-%d", AuditLogin, auditRetentionMax+199) {
		t.Error("the newest failed sign-in is missing")
	}
	// What users do makes room too, until few others are left.
	for i := range 200 {
		s.AddAuditEvent(event(20000+i, "u1", "vm.start", true))
	}
	if users, _ := count(); users != auditRetentionMax/2+200 || len(s.audit) != auditRetentionMax {
		t.Errorf("%d events of users in a log of %d", users, len(s.audit))
	}
	// A log without strangers loses its oldest event.
	all := make([]*models.AuditEvent, auditRetentionMax+1)
	for i := range all {
		all[i] = event(i, "u1", "vm.start", true)
	}
	if got := trimAudit(all); len(got) != auditRetentionMax || got[0] != all[1] {
		t.Errorf("%d events left, the first is %s", len(got), got[0].ID)
	}
}
