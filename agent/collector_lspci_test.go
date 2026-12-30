package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMissingLspciIsLoggedOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	var logged bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logged)
	report := func() int { return len(collectPCIDevices()) + len(collectGPUs()) }
	for range 3 {
		if n := report(); n != 0 {
			t.Fatalf("%d devices", n)
		}
	}
	if n := strings.Count(logged.String(), "\n"); n != 1 || !strings.Contains(logged.String(), "pciutils") {
		t.Errorf("%d lines:\n%s", n, logged.String())
	}
	if err := os.WriteFile(filepath.Join(dir, "lspci"), []byte("#!/bin/sh\necho '05:00.0 VGA compatible controller: Example'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if n := report(); n != 2 {
		t.Errorf("after the installation: %d", n)
	}
	if err := os.Remove(filepath.Join(dir, "lspci")); err != nil {
		t.Fatal(err)
	}
	report()
	if n := strings.Count(logged.String(), "\n"); n != 2 {
		t.Errorf("a new failure: %d lines", n)
	}
}
