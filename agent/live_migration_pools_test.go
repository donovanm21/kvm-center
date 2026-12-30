package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"kvm-center/internal/models"
)

// libvirt on the destination still lists web.img, but the file was deleted. It
// creates it again only after a refresh.
func TestLiveMigrationRefreshesTheDestinationPools(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
D=` + dir + `
if [ "$1" = -c ]; then shift 2; else case "$*" in "dumpxml web") cat $D/vm.xml ;; "domuuid web") echo ` + fakeUUID + ` ;; *) exit 1 ;; esac; exit; fi
case "$*" in
"list --all --uuid") echo ;;
"pool-list --name") printf 'pool a\nunused\n\n' ;;
"pool-dumpxml pool a") echo "<pool type='dir'><target><path>/pool a</path></target></pool>" ;;
"pool-dumpxml unused") echo "<pool type='dir'><target><path>/unused</path></target></pool>" ;;
"pool-refresh pool a") echo x >>$D/refreshed ;;
"vol-create-as pool a "*|"vol-delete --pool pool a "*) ;;
*) echo "error: unexpected $*" >&2; exit 1 ;;
esac
`
	for name, data := range map[string]string{"virsh": script, "vm.xml": `<domain><devices>
<disk type='file' device='disk'><source file='/pool a/web.img'/></disk>
<disk type='file' device='disk'><source file='/pool a/data.img'/></disk>
<disk type='file' device='disk'><source file='/elsewhere/new.img'/></disk>
<disk type='block' device='disk'><source dev='/dev/vg/lv'/></disk>
<disk type='file' device='cdrom'/></devices></domain>`} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for copyStorage, want := range map[string]string{"false": "", "true": "x\n"} {
		w := httptest.NewRecorder()
		handleMigrateWithChecks(w, models.CommandRequest{Action: "MIGRATE", Params: map[string]string{"destination": "192.0.2.20", "migration_transport": "tls", "copy_storage": copyStorage}}, "web",
			func(context.Context, string) (string, error) { return "running", nil },
			func(string, string) error { return nil },
			func([]string, string, string, string) ([]byte, error) {
				if got, _ := os.ReadFile(filepath.Join(dir, "refreshed")); string(got) != want {
					t.Errorf("copy_storage=%s: refreshed %q, want %q", copyStorage, got, want)
				}
				return nil, errors.New("synthetic")
			})
		os.Remove(filepath.Join(dir, "refreshed"))
	}
}
