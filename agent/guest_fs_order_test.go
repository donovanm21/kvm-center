package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"kvm-center/internal/models"
)

func TestGuestFilesystemsHaveAFixedOrder(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
[ "$1" = guestinfo ] || exit 1
i=0; for m in /var / /home /boot /srv /opt; do echo "fs.$i.mountpoint : $m"; echo "fs.$i.total-bytes : 1073741824"; i=$((i+1)); done
`
	if err := os.WriteFile(filepath.Join(bin, "virsh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for range 5 {
		var vm models.VM
		collectGuestInfo(context.Background(), &vm, "web")
		got := ""
		for _, fs := range vm.GuestFS {
			got += fs.Mountpoint + " "
		}
		if got != "/ /boot /home /opt /srv /var " {
			t.Fatalf("order: %s", got)
		}
	}
}
