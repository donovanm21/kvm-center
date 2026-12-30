package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestValidationFixtureRejectsSharedTargets(t *testing.T) {
	for _, tc := range [][2]string{
		{"mongodb://production:27017", "kvmc_validation_browser_123"},
		{"mongodb://user:pass@localhost", "kvmc_validation_browser_123"},
		{"mongodb://localhost", "production"},
		{"mongodb://localhost", "kvmc_validation_browser_"},
	} {
		if validateFixtureTarget(tc[0], tc[1]) == nil {
			t.Fatalf("accepted unsafe target %v", tc)
		}
	}
	if err := validateFixtureTarget("mongodb://127.0.0.1:27017", "kvmc_validation_browser_123"); err != nil {
		t.Fatal(err)
	}
}

func TestValidationFixtureDisablesExternalEffects(t *testing.T) {
	fx := buildFixtures()
	isolateValidationFixtures(fx)
	for _, h := range fx.hosts {
		if h.IP != "127.0.0.1" || h.AgentPort != 1 {
			t.Fatal("fixture contains external host endpoint")
		}
	}
	for _, p := range fx.policies {
		if p.Enabled {
			t.Fatal("snapshot scheduler remains enabled")
		}
	}
	for _, c := range fx.notif.Channels {
		if c.Enabled || c.WebhookURL != "" || c.EmailTo != "" {
			t.Fatal("external notification remains configured")
		}
	}
	// The server counts a migration in any other state as running, and refuses
	// commands for its VM.
	for _, m := range fx.migrations {
		if m.Status != "complete" && m.Status != "failed" && m.Status != "cancelled" {
			t.Fatalf("migration remains active: %s", m.Status)
		}
	}
}

func TestValidationJSONIsIsolatedAndNeverOverwrites(t *testing.T) {
	fx := buildFixtures()
	isolateValidationFixtures(fx)
	path := filepath.Join(t.TempDir(), "fixture.json")
	if err := writeValidationJSON(path, fx); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"hosts", "vms", "users", "features", "notifications"} {
		if len(decoded[field]) < 3 {
			t.Fatalf("missing JSON fixture field %s", field)
		}
	}
	if err := writeValidationJSON(path, fx); err == nil {
		t.Fatal("overwrote existing fixture")
	}
}

func TestSeedModesExcludeEachOther(t *testing.T) {
	const export, cleanup, mongo = "KVMC_VALIDATION_JSON", "KVMC_VALIDATION_CLEANUP", "KVM_CENTER_DEMO_MONGO_URL"
	for _, tc := range []struct {
		env map[string]string
		ok  bool
	}{
		{map[string]string{export: "/x/data.json"}, true},
		{map[string]string{export: "/x/data.json", mongo: ""}, true},
		{map[string]string{mongo: "mongodb://127.0.0.1"}, true},
		{map[string]string{mongo: "mongodb://127.0.0.1", cleanup: "1"}, true},
		{map[string]string{export: "/x/data.json", mongo: "mongodb://127.0.0.1"}, false},
		{map[string]string{export: "/x/data.json", cleanup: "1"}, false},
	} {
		if err := checkSeedMode(func(k string) string { return tc.env[k] }); (err == nil) != tc.ok {
			t.Errorf("%v: %v", tc.env, err)
		}
	}
}
