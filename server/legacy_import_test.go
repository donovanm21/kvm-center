//go:build integration

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"kvm-center/internal/models"
)

func TestMongoIntegrationLegacyImportPreservesHostlessDestination(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b := newMongoIntegrationBackend(t)
	d := &persistData{Users: map[string]*models.User{"current": {ID: "current", Username: "current", Enabled: true}}, Features: &models.Features{DisableVMCreate: true}}
	if err := b.Save(ctx, d); err != nil {
		t.Fatal(err)
	}
	before, err := b.Load(ctx)
	if err != nil || len(before.Hosts) != 0 || before.Users["current"] == nil {
		t.Fatalf("initial load: %v", err)
	}
	path := filepath.Join(t.TempDir(), "data.json")
	const raw = `{"hosts":{"stale":{"id":"stale"}},"features":{"disable_vm_create":false}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	selected, bootErr := bootstrapBackend(b.uri, b.dbName, path)
	if bootErr != nil || selected == nil {
		t.Fatalf("existing Mongo database did not start: %v", bootErr)
	}
	closeBootBackend(selected)
	after, err := b.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Users["current"] == nil || !after.Users["current"].Enabled || after.Features == nil || !after.Features.DisableVMCreate || len(after.Hosts) != 0 {
		t.Errorf("existing destination changed during startup: users=%d hosts=%d startup_error=%v", len(after.Users), len(after.Hosts), bootErr)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != raw {
		t.Error("legacy source was changed or archived")
	}
}

func TestMongoIntegrationLegacyImportFreshDestination(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	b := newMongoIntegrationBackend(t)
	path := filepath.Join(t.TempDir(), "data.json")
	const raw = `{"hosts":{"source":{"id":"source"}}}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		selected, err := bootstrapBackend(b.uri, b.dbName, path)
		if err != nil {
			t.Fatal(err)
		}
		closeBootBackend(selected)
		// Restart before Store hydration, as if the process stopped after import.
		if next, err := bootstrapBackend("", "", path); err == nil || next != nil {
			t.Fatal("restart without MongoDB configuration selected JSON")
		}
		got, err := b.Load(ctx)
		if err != nil || len(got.Hosts) != 1 || got.Hosts["source"] == nil {
			t.Fatalf("import on boot %d: %v", i, err)
		}
		if data, err := os.ReadFile(path + ".migrated"); err != nil || string(data) != raw {
			t.Fatal("missing or changed archive")
		}
	}
}
