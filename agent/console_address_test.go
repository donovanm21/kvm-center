package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A display can listen on one address of the host only. It does not answer on
// 127.0.0.1 then.
func TestVNCAddressIsTheOneLibvirtNames(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for display, want := range map[string]string{
		":0":           "127.0.0.1:5900", // listens on 0.0.0.0
		"127.0.0.1:12": "127.0.0.1:5912",
		"192.0.2.10:3": "192.0.2.10:5903",
		"::1:1":        "[::1]:5901",
		":::2":         "[::]:5902",
		"":             "",
		"nonsense":     "",
	} {
		script := "#!/bin/sh\ncase $1 in domstate) echo running;; vncdisplay) echo '" + display + "';; *) exit 9;; esac\n"
		if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if got, err := getVNCAddr("web"); got != want || (err == nil) != (want != "") {
			t.Errorf("virsh vncdisplay prints %q: address %q, %v; want %q", display, got, err, want)
		}
	}
}
