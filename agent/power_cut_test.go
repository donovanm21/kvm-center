package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kvm-center/internal/models"
)

// A guest that ignores the shutdown request loses what it has not written yet,
// so everything that cuts its power has to say so, and only then.

// deafGuest makes the source host's VM ignore a shutdown request.
const deafGuest = `[ "$host $cmd" = "src shutdown" ] && exit 0`

func shortPowerWaits(t *testing.T) {
	t.Helper()
	wait, poll, stop := powerCycleWait, powerCyclePoll, migrationStopWait
	powerCycleWait, powerCyclePoll, migrationStopWait = 50*time.Millisecond, time.Millisecond, time.Second
	t.Cleanup(func() { powerCycleWait, powerCyclePoll, migrationStopWait = wait, poll, stop })
}

func TestPowerCycleSaysWhenItCutThePower(t *testing.T) {
	for name, tc := range map[string]struct {
		hook string
		cut  bool
	}{
		"guest shuts down":     {"", false},
		"guest does not react": {deafGuest, true},
		"guest is off at that moment": {`if [ "$cmd" = shutdown ]; then exit 0; fi
if [ "$cmd" = destroy ]; then echo "shut off" >"$vms/$1/state"; echo "error: domain is not running" >&2; exit 1; fi`, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeHosts(t)
			shortPowerWaits(t)
			f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
			if tc.hook != "" {
				f.write("hook", tc.hook)
			}
			out, err := powerCycleVM("web")
			if err != nil || f.read("src/vms/web/state") != "running" {
				t.Fatalf("%v, %s; state %q", err, out, f.read("src/vms/web/state"))
			}
			if got := strings.Contains(string(out), "its power was cut"); got != tc.cut {
				t.Errorf("answer %q, want a note: %v", out, tc.cut)
			}
		})
	}
}

func TestPowerCycleFailsWhenTheVMCannotBeStopped(t *testing.T) {
	f := newFakeHosts(t)
	shortPowerWaits(t)
	f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	f.write("hook", deafGuest+`; [ "$cmd" = destroy ] && { echo "error: device or resource busy" >&2; exit 1; }`)
	out, err := powerCycleVM("web")
	if err == nil || !strings.Contains(string(out), "could not be stopped") || !strings.Contains(string(out), "busy") {
		t.Fatalf("%v, %s", err, out)
	}
	if got := f.read("src/started"); got != "" {
		t.Errorf("started: %s", got)
	}
}

func TestRaisingLimitsSaysWhenItCutThePower(t *testing.T) {
	t.Run("CPU", func(t *testing.T) { raiseLimits(t, map[string]string{"vcpus": "2"}) })
	t.Run("CPU and memory", func(t *testing.T) { raiseLimits(t, map[string]string{"vcpus": "2", "mem_mb": "2048"}) })
}

func raiseLimits(t *testing.T, params map[string]string) {
	f := newFakeHosts(t)
	shortPowerWaits(t)
	f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	f.write("hook", deafGuest+`
case "$cmd $*" in
"setvcpus "*--maximum*) [ "$(cat "$vms/web/state")" = "shut off" ] || { echo "error: domain is running" >&2; exit 1; }; : >"$FAKE/raised"; exit 0 ;;
"setvcpus "*) [ -e "$FAKE/raised" ] && exit 0; echo "error: invalid argument: requested vcpus is greater than max allowable vcpus for the domain: 2 > 1" >&2; exit 1 ;;
"setmaxmem "*|"setmem "*) exit 0 ;;
esac`)
	params["allow_shutdown"] = "true"
	w := httptest.NewRecorder()
	handleEditVM(w, models.CommandRequest{Action: "EDIT_VM", VMName: "web", Params: params}, "web")
	if body := w.Body.String(); !strings.Contains(body, `"success":true`) || !strings.Contains(body, "its power was cut") {
		t.Fatalf("answer %s", body)
	}
	if got := f.read("src/vms/web/state"); got != "running" {
		t.Errorf("state %q", got)
	}
}

func TestOfflineMigrationSaysWhenItCutThePower(t *testing.T) {
	for _, transport := range []string{"tls", "ssh"} {
		for hook, cut := range map[string]bool{"": false, deafGuest: true} {
			f := newFakeHosts(t)
			shortPowerWaits(t)
			f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
			if hook != "" {
				f.write("hook", hook)
			}
			startOfflineMigrate("web", "198.51.100.2", "", false, transport, f.withAgent(MTLSOptions{}))
			status := func() MigrationStatus { migStatusMu.RLock(); defer migStatusMu.RUnlock(); return migStatus }
			for end := time.Now().Add(20 * time.Second); status().Active && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
			got := status()
			if got.Phase != "complete" || strings.Contains(got.Detail, "its power was cut") != cut {
				t.Errorf("%s, power cut %v: %s, %q", transport, cut, got.Phase, got.Detail)
			}
		}
	}
}
