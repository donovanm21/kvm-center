package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// libvirt pauses a VM whose storage is full. "virsh start" refuses such a VM.
func TestStartContinuesAPausedVM(t *testing.T) {
	resumeWait = 0
	const virsh = `#!/bin/sh
dir=$(dirname "$0"); echo "$*" >>"$dir/log"
case $1 in
domstate) cat "$dir/state" ;;
start) grep -q "shut off" "$dir/state" || { echo "error: Domain is already active" >&2; exit 1; }; echo "running (booted)" >"$dir/state"; echo "Domain started" ;;
resume) [ -e "$dir/full" ] || echo "running (unpaused)" >"$dir/state"; echo "Domain resumed" ;;
*) exit 1 ;;
esac
`
	for name, c := range map[string]struct {
		state      string
		full       bool
		want, last string
	}{
		"storage was full":      {"paused (I/O error)", false, "Domain resumed", "running (unpaused)"},
		"storage still is full": {"paused (I/O error)", true, "paused again", "paused (I/O error)"},
		"paused by hand":        {"paused (user)", false, "Domain resumed", "running (unpaused)"},
		"arrives by migration":  {"paused (migrating)", false, "already active", "paused (migrating)"},
		"off":                   {"shut off (shutdown)", false, "Domain started", "running (booted)"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(file, text string) {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write("virsh", virsh)
			write("state", c.state+"\n")
			if c.full {
				write("full", "")
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			w := httptest.NewRecorder()
			runCommandBody(w, models.CommandRequest{Action: "START", VMName: "web"})
			state, _ := os.ReadFile(filepath.Join(dir, "state"))
			if !strings.Contains(w.Body.String(), c.want) || strings.TrimSpace(string(state)) != c.last {
				t.Errorf("%s is %s", w.Body, state)
			}
			if refused := w.Code != 200; refused != (c.last == c.state) {
				t.Errorf("status %d", w.Code)
			}
		})
	}
}
