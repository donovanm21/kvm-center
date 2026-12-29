//go:build integration

package main

import (
	"testing"

	"kvm-center/internal/models"
)

// During a live migration both hosts report the VM: it runs on one and is
// paused on the other. That must not stop the server from saving or backing up
// everything else.
func TestMongoIntegrationVMOnTwoHosts(t *testing.T) {
	for _, running := range []string{"host-a", "host-b"} {
		t.Run(running, func(t *testing.T) {
			b := newMongoIntegrationBackend(t)
			vm := func(host string) *models.VM {
				v := &models.VM{UUID: "11111111-1111-4111-8111-111111111111", HostID: host, Name: "moving", State: models.VMPaused}
				if host == running {
					v.State = models.VMRunning
				}
				return v
			}
			data := &persistData{
				Hosts: map[string]*models.Host{"host-a": {ID: "host-a"}, "host-b": {ID: "host-b"}},
				VMs:   map[string][]*models.VM{"host-a": {vm("host-a")}, "host-b": {vm("host-b")}},
				Users: map[string]*models.User{"user-one": {ID: "user-one", Username: "fixture-user", PasswordHash: "fixture-hash", Enabled: true}},
			}
			if err := b.Save(t.Context(), data); err != nil {
				t.Fatalf("Save: %v", err)
			}
			got, err := b.Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got.Users["user-one"] == nil {
				t.Error("the user was not saved")
			}
			if len(got.VMs[running]) != 1 || len(got.VMs) != 1 {
				t.Errorf("loaded VMs %v, want the running copy on %s only", got.VMs, running)
			}
			overlay, err := b.captureEntityOverlay(t.Context(), data)
			if err != nil {
				t.Fatalf("backup: %v", err)
			}
			data.EntityOverlay = overlay
			if err := newMongoIntegrationBackend(t).restoreEntitySnapshot(t.Context(), data); err != nil {
				t.Fatalf("restore: %v", err)
			}
		})
	}
}
