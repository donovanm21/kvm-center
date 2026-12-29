package main

import (
	"context"
	"net/http"
	"testing"

	"kvm-center/internal/models"
)

// The last check before a migration is sent can refuse it when its record
// exists already. A record that stays "running" blocks both hosts, and the
// drain that made it waits for its end.
func TestRefusalAfterTheRecordEndsIt(t *testing.T) {
	for name, migrate := range map[string]func(*Store, *models.User) bool{
		"drain": func(s *Store, _ *models.User) bool {
			return drainOneVM(context.Background(), s, "source", s.vms["source"][0], &models.Host{ID: "target", IP: "192.0.2.3"}, "live") != nil
		},
		"request": func(s *Store, u *models.User) bool {
			return migrationRequest(s, u, affinityRequest("192.0.2.3")).Code == http.StatusConflict
		},
	} {
		t.Run(name, func(t *testing.T) {
			refused := 0
			for i := 0; i < 100 && refused == 0; i++ {
				s, u, _ := affinityStore(t)
				done := make(chan struct{})
				for range 2 { // one of them waits for the lock while the record is added, and gets it next
					go func() { // the source gets another address as soon as there is a record
						for changed := false; !changed; {
							select {
							case <-done:
								return
							default:
							}
							s.mu.Lock()
							if changed = len(s.migrations) > 0; changed {
								s.hosts["source"].AgentPort = 1
							}
							s.mu.Unlock()
						}
					}()
				}
				failed := migrate(s, u)
				close(done)
				for _, m := range s.GetMigrations() {
					if failed && m.Error == "affinity source address changed before dispatch" {
						refused++
					}
					if m.Status == "running" {
						t.Fatalf("attempt %d: the record of a migration that was never sent is still running", i)
					}
				}
			}
			if refused == 0 {
				t.Log("the address never changed at the right moment")
			}
		})
	}
}
