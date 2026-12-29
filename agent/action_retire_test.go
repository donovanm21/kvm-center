package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetireKeepsTheServerInTheSameFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kvm-center")
	put := func(names ...string) {
		for _, name := range names {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	agent := []string{"kvm-center-agent", "kvm-center-agent.new", "kvm-center-agent.previous", "kvm-center-agent.previous.old", ".kvm-center-agent-new-123", ".agent-update.Ab12Cd"}
	server := []string{".env", "docker-compose.yml", ".git/config", "agent/main.go"}
	put(agent...)
	put(server...)
	if err := removeAgentFiles(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range agent {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", name, err)
		}
	}
	for _, name := range server {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s of the server is gone: %v", name, err)
		}
	}

	// A folder that holds nothing but the agent goes with it.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	put(agent...)
	if err := removeAgentFiles(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the empty folder is still there (%v)", err)
	}
	if err := removeAgentFiles(dir); err != nil {
		t.Errorf("nothing left to remove: %v", err)
	}
}

func TestRetireRemovesOnlyItsOwnHook(t *testing.T) {
	shipped, err := os.ReadFile("../scripts/libvirt-hooks-qemu.sh")
	if err != nil {
		t.Fatal(err)
	}
	own := string(shipped)
	for _, c := range []struct {
		name, hook string
		removed    bool
	}{
		{"as installed", own, true},
		{"with the port of the agent", strings.ReplaceAll(own, "127.0.0.1:8081", "127.0.0.1:9091"), true},
		{"written by the owner", "#!/bin/sh\niptables -t nat -A PREROUTING\n", false},
		{"merged by the owner", own + "\n/usr/local/bin/my-network-setup \"$@\"\n", false},
	} {
		path := filepath.Join(t.TempDir(), "qemu")
		if err := os.WriteFile(path, []byte(c.hook), 0o755); err != nil {
			t.Fatal(err)
		}
		err := removeMigrationHook(path)
		_, statErr := os.Lstat(path)
		if removed := os.IsNotExist(statErr); removed != c.removed || (err == nil) != c.removed {
			t.Errorf("%s: removed %v, want %v (%v)", c.name, removed, c.removed, err)
		}
	}
	if err := removeMigrationHook(filepath.Join(t.TempDir(), "qemu")); err != nil {
		t.Errorf("no hook: %v", err)
	}
}
