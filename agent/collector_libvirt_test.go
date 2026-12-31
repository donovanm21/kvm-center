package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Reports must tell a libvirt that does not answer from a host without VMs,
// and must not wait for it for ever.
func TestReportsWhenLibvirtDoesNotAnswer(t *testing.T) {
	virshTimeout, vmTimeout = 300*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { virshTimeout, vmTimeout = 20*time.Second, 10*time.Second })
	const web = `"dominfo web") printf 'UUID:  11111111-1111-4111-8111-111111111111\nState: running\n' ;;
"pool-list --all --name") echo default ;;
`
	for _, tc := range []struct {
		name, virsh string
		vms         int
		failure     string
	}{
		{"stopped", `*) echo "error: failed to connect to the hypervisor" >&2; exit 1 ;;`, 0, "failed to connect"},
		{"hangs", `*) exec sleep 30 ;;`, 0, "did not answer"},
		{"no pools", `"list --all --name") echo web ;;
"dominfo web") echo "State: running" ;;
*) echo "error: broken" >&2; exit 1 ;;`, 0, "broken"},
		{"one VM hangs", `"list --all --name") echo web ;;
` + web + `*) exec sleep 30 ;;`, 1, ""},
		{"a VM deleted meanwhile", `"list --all --name") echo web; [ -e "$0.second" ] || echo gone; touch "$0.second" ;;
` + web + `*) echo "error: failed to get domain" >&2; exit 1 ;;`, 1, ""},
		{"gone in the middle", `"list --all --name") [ -e "$0.second" ] && exit 1; touch "$0.second"; echo web ;;
*) exit 1 ;;`, 0, "exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			script := "#!/bin/sh\n[ \"$1\" = --version ] && exit\ncase \"$*\" in\n" + tc.virsh + "\nesac\n"
			if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			start := time.Now()
			p := CollectTelemetry(0)
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("took %s", took)
			}
			if len(p.VMs) != tc.vms || !strings.Contains(p.LibvirtError, tc.failure) || (tc.failure == "") != (p.LibvirtError == "") {
				t.Errorf("%d VMs, error %q", len(p.VMs), p.LibvirtError)
			}
			if tc.vms == 1 && p.VMs[0].UUID != "11111111-1111-4111-8111-111111111111" {
				t.Errorf("reported %+v", p.VMs[0])
			}
		})
	}
}

func TestTelemetryAgentRevisionWithoutLibvirt(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	original := GitSHA
	t.Cleanup(func() { GitSHA = original })
	rev := strings.Repeat("0123456789", 4)
	for _, stamp := range []string{rev, "dev", rev + "-dirty"} {
		GitSHA = stamp
		body, err := json.Marshal(CollectTelemetry(0))
		if err != nil {
			t.Fatal(err)
		}
		var report map[string]any
		if err := json.Unmarshal(body, &report); err != nil {
			t.Fatal(err)
		}
		got, present := report["agent_revision"]
		if present != (stamp == rev) || (present && got != rev) {
			t.Errorf("build %q reported revision %v", stamp, got)
		}
	}
}
