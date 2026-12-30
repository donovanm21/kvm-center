package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// The address becomes part of a libvirt URI and of ssh's arguments.
func TestMigrationsRefuseWhatIsNoAddress(t *testing.T) {
	newFakeHosts(t).addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	for dest, ok := range map[string]bool{
		"192.0.2.20": true, "2001:db8::7": true, "hv02": true, "hv02.example.test": true,
		"": false, "-oX=y": false, "192.0.2.20/system?x=y#": false, "root@192.0.2.20": false, "hv02:22": false, "hv02 x": false, "hv02\n": false, "hv02.": false,
	} {
		started := 0
		req := models.CommandRequest{Params: map[string]string{"destination": dest}}
		live, offline := httptest.NewRecorder(), httptest.NewRecorder()
		handleMigrateWithChecks(live, req, "web",
			func(context.Context, string) (string, error) { return "running", nil },
			func(string, string) error { return nil },
			func([]string, string, string, string) ([]byte, error) { started++; return nil, nil })
		handleOfflineMigrateWithStarter(offline, req, "web", func(string, string, string, bool, string, MTLSOptions) { started++ })
		if ok && started != 2 || !ok && (started != 0 || !strings.Contains(live.Body.String(), "requires the address") || !strings.Contains(offline.Body.String(), "requires the address")) {
			t.Errorf("%q: %d migrations started: %s%s", dest, started, live.Body, offline.Body)
		}
	}
}
