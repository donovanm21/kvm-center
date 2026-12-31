package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineMigrationSourceRemovalRefused(t *testing.T) {
	for _, transport := range []string{"tls", "ssh"} {
		t.Run(transport, func(t *testing.T) {
			f := newFakeHosts(t)
			f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
			f.write("src/vms/web/autostart", "enabled")
			f.write("hook", `if [ "$host" = src ] && [ "$cmd" = undefine ]; then
  echo "error: failed to remove domain configuration" >&2
  exit 1
fi
`)
			status := endOfMigration(t, f, transport, func() {})
			if status.Active || status.Phase != "complete" || status.Progress != 100 || status.Error != "" {
				t.Fatalf("unexpected migration outcome: %+v", status)
			}
			if got := f.read("src/images/web.qcow2"); got != "QFIguest data" {
				t.Errorf("source definition retained without its original disk: %q", got)
			}
			if f.read("src/vms/web/state") != "shut off" || f.read("dst/vms/web/state") != "running" || f.read("dst/images/web-vda.qcow2") != "QFIguest data" {
				t.Error("the destination must stay authoritative after handoff")
			}
			if _, err := os.Stat(filepath.Join(f.dir, "src/vms/web/autostart")); !os.IsNotExist(err) {
				t.Error("source can start again at host boot")
			}
			if _, err := os.Stat(filepath.Join(f.dir, "dst/vms/web/autostart")); err != nil {
				t.Error("destination lost autostart")
			}
			if warning := status.Detail; !strings.Contains(warning, "Do not start") || !strings.Contains(warning, "retained") || !strings.Contains(warning, "autostart disabled") {
				t.Errorf("missing cleanup warning: %q", warning)
			}
			if !strings.Contains(f.read("log"), "src undefine "+fakeUUID) {
				t.Error("did not exercise source removal")
			}
		})
	}
}

func TestOfflineMigrationSourceAutostartRefused(t *testing.T) {
	for _, transport := range []string{"tls", "ssh"} {
		t.Run(transport, func(t *testing.T) {
			f := newFakeHosts(t)
			f.addVM("src", "web", fakeUUID, "shut off", "qcow2", "data")
			f.write("src/vms/web/autostart", "enabled")
			f.write("hook", `if [ "$host" = src ]; then
  case "$cmd" in undefine|autostart) echo "error: read-only configuration" >&2;exit 1 ;; esac
fi
`)
			status := endOfMigration(t, f, transport, func() {})
			if status.Active || status.Phase != "complete" || status.Progress != 100 || status.Error != "" {
				t.Fatalf("unexpected migration outcome: %+v", status)
			}
			if got := status.Detail; !strings.Contains(got, "Check source autostart") || !strings.Contains(got, "retained") {
				t.Errorf("operator needs to check source autostart: %q", got)
			}
			if f.read("src/images/web.qcow2") != "QFIdata" || f.read("dst/images/web-vda.qcow2") != "QFIdata" || f.read("dst/vms/web/state") != "shut off" {
				t.Error("failed cleanup must preserve both disks and the stopped destination")
			}
		})
	}
}

func TestOfflineMigrationSourceReplacedBeforeCopy(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "original")
		const other = "cccccccc-cccc-cccc-cccc-cccccccccccc"
		f.addVM("src", "spare", other, "shut off", "qcow2", "other")
		// Another operator renames both guests after shutdown, before the agent
		// reads the inactive definition to send to the destination.
		f.write("hook", `if [ "$host $cmd $*" = "src dumpxml --inactive --security-info web" ]; then
   mv "$vms/web" "$vms/old"
   mv "$vms/spare" "$vms/web"
   sed -i 's|<name>web</name>|<name>old</name>|' "$vms/old/xml"
   sed -i 's|<name>spare</name>|<name>web</name>|' "$vms/web/xml"
fi
`)
		if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(err.Error(), "UUID changed") {
			t.Errorf("expected an identity change error, got %v", err)
		}
		if f.read("src/vms/old/uuid") != fakeUUID || f.read("src/vms/web/uuid") != other || f.read("src/vms/web/state") != "shut off" || f.read("dst/vms/web/uuid") != "" || f.read("src/images/spare.qcow2") != "QFIother" || f.read("src/images/web.qcow2") != "QFIoriginal" {
			t.Error("source cleanup or rollback acted on the wrong VM")
		}
	})
}
