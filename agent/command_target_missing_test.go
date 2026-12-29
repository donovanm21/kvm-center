package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// The task and the web UI show this text, so it must say what is wrong.
func TestCommandTargetLookupSaysWhatVirshSaid(t *testing.T) {
	for name, c := range map[string]struct{ stderr, want string }{
		"VM is gone":          {"error: failed to get domain 'x'", "not on this host"},
		"libvirt not running": {"error: failed to connect to the hypervisor\nerror: Failed to connect socket", "failed to connect to the hypervisor"},
		"nothing said":        {"", "exit status 1"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("VIRSH_STDERR", c.stderr)
			if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte("#!/bin/sh\nprintf '%s' \"$VIRSH_STDERR\" >&2\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			for _, req := range []models.CommandRequest{
				{Action: "START", VMUUID: "11111111-1111-4111-8111-111111111111", VMName: "one"},
				{Action: "START", VMName: "one"},
			} {
				_, err := resolveNativeCommandTarget(req)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%+v: %v", req, err)
				}
			}
		})
	}
}
