package main

import (
	"fmt"
	"net"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A database that accepts connections and never answers, as behind a firewall
// that drops packets, must not stop requests that do not need it.
func TestSilentDatabaseDoesNotStopTheServer(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	const vm = "11111111-1111-4111-8111-111111111111"
	for name, ask := range map[string]func(*Store){
		"sign-in":      func(s *Store) { _, _ = s.CreateSession("u1", "test") },
		"token":        func(s *Store) { _, _, _ = s.CreateAPIToken("t", "u1", "user", time.Time{}, nil) },
		"alarms":       func(s *Store) { _ = s.SetResourceAlarms(nil) },
		"guest report": func(s *Store) { _, _ = s.ApplyGuestTelemetry(&models.GuestTelemetryPayload{VMUUID: vm}) },
		"backup":       func(s *Store) { _, _ = s.ExportSnapshot() },
		"passthrough":  func(s *Store) { _, _ = s.PassthroughEvidence(t.Context(), vm) },
		"switch":       func(s *Store) { _ = s.migrateSnapshot(t.Context(), NewJSONBackend(t.TempDir()+"/new.json")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			s.vms["h1"] = []*models.VM{{UUID: vm, Name: "vm", HostID: "h1"}}
			s.backend = NewMongoBackend("mongodb://"+silent.Addr().String(), "test")
			finished := make(chan struct{})
			go func() { ask(s); close(finished) }()
			time.Sleep(300 * time.Millisecond)
			select {
			case <-finished:
				t.Fatal("did not ask the database")
			default:
			}
			began := time.Now()
			s.mu.Lock()
			s.mu.Unlock()
			if waited := time.Since(began); waited > time.Second {
				t.Errorf("everything else waited %v", waited)
			}
			<-finished
		})
	}
}

func TestSignInWithDataThatCannotBeBackedUp(t *testing.T) {
	s := newTestStore(t)
	for i := range 10001 {
		id := fmt.Sprintf("group-%05d", i)
		s.groups[id] = &models.Group{ID: id}
	}
	if _, err := s.CreateSession("u1", "test"); err != nil {
		t.Errorf("a large inventory keeps everybody out: %v", err)
	}
}

func TestSignInWhileTheAccountIsChanged(t *testing.T) {
	s := newTestStore(t)
	before := s.GetUserByID("u1")
	if err := s.UpdateUser("u1", func(u *models.User) error { u.PasswordHash = "new"; return nil }); err != nil {
		t.Fatal(err)
	}
	sess := models.Session{Token: "t", UserID: "u1"}
	if s.addSession(sess, before) == nil {
		t.Error("a session with the old password survived")
	}
	if err := s.addSession(sess, s.GetUserByID("u1")); err != nil {
		t.Error(err)
	}
}
