package main

import (
	"bytes"
	"log"
	"maps"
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

// lspci leaves the domain out only on a host that has no other than 0000, and
// takes an address without a domain for one in every domain.
func TestPCIDevicesOfSeveralDomains(t *testing.T) {
	const fakeLspci = `#!/bin/sh
always= addr=
while [ $# -gt 0 ]; do case $1 in -D) always=1 ;; -nn) ;; -s) addr=$2; shift ;; *) exit 1 ;; esac; shift; done
while read -r device; do
  full=${device%% *}
  case $addr in "") ;; *:*:*) [ "$full" = "$addr" ] || continue ;; *) [ "${full#*:}" = "$addr" ] || continue ;; esac
  [ -n "$always" ] || [ -n "$SEVERAL" ] || device=${device#*:}
  echo "$device"
done <"$DEVICES"
`
	type found map[string]int
	for name, c := range map[string]struct {
		several string
		devices string
		groups  map[string]string
		want    found
	}{
		"one domain": {"", "0000:05:00.0 VGA compatible controller: Card A\n0000:06:00.0 Audio device: Sound\n",
			map[string]string{"7": "0000:05:00.0"}, found{"05:00.0": 7, "06:00.0": -1}},
		"several domains": {"1", "0000:05:00.0 VGA compatible controller: Card A\n0001:05:00.0 VGA compatible controller: Card B\n10000:01:00.0 Non-Volatile memory controller: Disk\n",
			map[string]string{"7": "0000:05:00.0", "8": "0001:05:00.0", "9": "10000:01:00.0"},
			found{"05:00.0": 7, "0001:05:00.0": 8, "10000:01:00.0": 9}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, text := range map[string]string{"lspci": fakeLspci, "devices": c.devices} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("DEVICES", filepath.Join(dir, "devices"))
			t.Setenv("SEVERAL", c.several)
			defer func(old string) { iommuGroupsDir = old }(iommuGroupsDir)
			iommuGroupsDir = filepath.Join(dir, "groups")
			for group, device := range c.groups {
				if err := os.MkdirAll(filepath.Join(iommuGroupsDir, group, "devices", device), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			got := found{}
			for _, d := range collectPCIDevices() {
				got[d.Address] = d.IOMMUGroup
			}
			if !maps.Equal(got, c.want) {
				t.Errorf("groups %v, want %v", got, c.want)
			}
			if desc := lspciDesc("0000:05:00.0"); desc != "VGA compatible controller: Card A" {
				t.Errorf("description %q", desc)
			}
		})
	}
}
