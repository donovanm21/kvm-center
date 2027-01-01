package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kvm-center/internal/durable"
	"kvm-center/internal/models"
)

// withAgent adds the agent of the destination, which acts on the directory dst.
func (f fakeHosts) withAgent(o MTLSOptions) MTLSOptions {
	f.t.Helper()
	dest := newFakeAgent(f)
	o.DestAgent, o.Grant, o.DestBoot = strings.TrimPrefix(dest.URL, "http://"), dest.grant(f.t, "g", time.Minute), bootID()
	return o
}

type fakeAgent struct {
	*httptest.Server
	key ed25519.PrivateKey
}

func newFakeAgent(f fakeHosts) *fakeAgent {
	f.t.Helper()
	server := newKeyServer(f.t)
	url, sync := telemetryServerURL, durable.Sync
	telemetryServerURL = server.URL
	durable.Sync = func(file *os.File) error {
		if f.read("unsynced") != "" {
			return errors.New("input/output error")
		}
		log, err := os.OpenFile(filepath.Join(f.dir, "log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			_, err = log.WriteString("dst sync " + file.Name() + "\n")
			log.Close()
		}
		return err
	}
	mux := commandMux()
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The source does nothing until it has the answer.
		os.Setenv("FAKE_HOST", "dst")
		defer os.Unsetenv("FAKE_HOST")
		mux.ServeHTTP(w, r)
	}))
	f.t.Cleanup(func() { dest.Close(); telemetryServerURL, durable.Sync = url, sync })
	return &fakeAgent{dest, server.key}
}

func (a *fakeAgent) grant(t *testing.T, id string, valid time.Duration) string {
	t.Helper()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	return signedGrant(a.key, models.MigrationGrant{ID: id, Dest: host, VMUUID: fakeUUID, VMName: "web", ExpiresAt: time.Now().Add(valid).Unix()})
}

func signedGrant(key ed25519.PrivateKey, g models.MigrationGrant) string {
	payload, _ := json.Marshal(g)
	wire, _ := json.Marshal(models.SignedGrant{Payload: payload, Signature: ed25519.Sign(key, payload)})
	return base64.StdEncoding.EncodeToString(wire)
}

// The source is the only copy that is sure to survive a power cut until the
// destination has written out what it received.
func TestOfflineMigrationWaitsForTheStorage(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		nvram := filepath.Join(f.dir, "src/images/web.fd")
		f.write("src/images/web.fd", "variables")
		f.write("src/vms/web/xml", strings.Replace(f.read("src/vms/web/xml"), "<devices>", "<os><nvram>"+nvram+"</nvram></os><devices>", 1))
		if err := migrate(MTLSOptions{}); err != nil {
			t.Fatal(err)
		}
		log := strings.Split(f.read("log"), "\n")
		at := func(want ...string) int {
			return slices.IndexFunc(log, func(line string) bool {
				return !slices.ContainsFunc(want, func(w string) bool { return !strings.Contains(line, w) })
			})
		}
		defined, started, removed := at("dst define"), at("dst start"), at("src undefine")
		for _, file := range []string{"/dst/images/web-vda.qcow2", "/dst/images/web-nvram.fd"} {
			if synced := at("dst sync", file); synced < defined || synced > started || started > removed {
				t.Errorf("%s was written out in line %d:\n%s", file, synced, strings.Join(log, "\n"))
			}
		}
	})
}

func TestOfflineMigrationKeepsTheSourceWhenTheStorageFails(t *testing.T) {
	eachTransport(t, func(t *testing.T, f fakeHosts, migrate func(MTLSOptions) error) {
		f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
		f.write("unsynced", "yes")
		if err := migrate(MTLSOptions{}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "input/output error") {
			t.Errorf("got %v", err)
		}
		f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
		if left, _ := os.ReadDir(filepath.Join(f.dir, "dst/images")); len(left) != 0 || f.read("dst/vms/web/uuid") != "" || f.read("dst/started") != "" {
			t.Errorf("left on the destination: %v, VM %q, started %q", left, f.read("dst/vms/web/uuid"), f.read("dst/started"))
		}
	})
}

// After a restart, writing out succeeds for a file that has lost its content.
func TestOfflineMigrationNoticesARestartOfTheDestination(t *testing.T) {
	f := newFakeHosts(t)
	f.addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	o := f.withAgent(MTLSOptions{})
	o.DestBoot = "before"
	if err := offlineMigrateMTLS(context.Background(), "web", "198.51.100.2", o); !errors.Is(err, errDestinationRestarted) {
		t.Errorf("tls: %v", err)
	}
	f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")

	f.write("hook", `[ "$cmd" = scp ] && : >"$FAKE/restarted"`)
	f.write("bin/cat", `#!/bin/sh
case $1 in */boot_id) [ -e "$FAKE/restarted" ] && echo after || echo before ;; *) exec /bin/cat "$@" ;; esac
`)
	if err := os.Chmod(filepath.Join(f.dir, "bin/cat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := offlineMigrate(context.Background(), "web", "198.51.100.2", false, MTLSOptions{}); !errors.Is(err, errDestinationRestarted) {
		t.Errorf("ssh: %v", err)
	}
	f.untouched("src", "web", fakeUUID, "running", "qcow2", "guest data")
}

func TestOfflineMigrationNeedsAnAgentThatConfirms(t *testing.T) {
	f := newFakeHosts(t)
	dest := newFakeAgent(f)
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":"accepted","grant_id":"g"}`))
	}))
	defer old.Close()
	for _, c := range []struct {
		name, url, grant, keepRaw, want string
	}{
		{"current agent", dest.URL, dest.grant(t, randomID(t), time.Minute), "", ""},
		{"old agent", old.URL, "grant", "", "too old"},
		{"old agent, disks over SSH", old.URL, "grant", "true", ""},
		{"no grant", dest.URL, "", "", "no permission"},
		{"refused", dest.URL, dest.grant(t, randomID(t), -time.Minute), "", "expired"},
	} {
		t.Run(c.name, func(t *testing.T) {
			host, port, err := net.SplitHostPort(strings.TrimPrefix(c.url, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			started := false
			w := httptest.NewRecorder()
			handleOfflineMigrateWithStarter(w, models.CommandRequest{Params: map[string]string{
				"destination": host, "destination_agent_port": port, "migration_transport": "tls", "grant": c.grant, "keep_raw": c.keepRaw,
			}}, "web", func(_, _, _ string, _ bool, _ string, o MTLSOptions) {
				started = true
				if c.keepRaw == "" && (o.Grant != c.grant || o.DestAgent != net.JoinHostPort(host, port) || o.DestBoot != bootID()) {
					t.Errorf("options %+v", o)
				}
			})
			if started != (c.want == "") || !strings.Contains(w.Body.String(), c.want) {
				t.Errorf("started %v: %s", started, w.Body)
			}
		})
	}
}

func randomID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

func TestSyncVMNeedsAGrantForThisHost(t *testing.T) {
	f := newFakeHosts(t)
	f.addVM("dst", "web", fakeUUID, "shut off", "qcow2", "guest data")
	dest := newFakeAgent(f)
	host, _ := os.Hostname()
	_, other, _ := ed25519.GenerateKey(nil)
	valid := models.MigrationGrant{ID: "g", Dest: host, VMUUID: fakeUUID, ExpiresAt: time.Now().Add(-3 * time.Hour).Unix()}
	elsewhere, noVM := valid, valid
	elsewhere.Dest, noVM.VMUUID = "another-host", "web"
	for name, c := range map[string]struct {
		grant string
		ok    bool
	}{
		"expired during the copy": {signedGrant(dest.key, valid), true},
		"another key":             {signedGrant(other, valid), false},
		"another host":            {signedGrant(dest.key, elsewhere), false},
		"no UUID":                 {signedGrant(dest.key, noVM), false},
		"nothing":                 {"", false},
	} {
		answer, err := postGrant(context.Background(), strings.TrimPrefix(dest.URL, "http://"), "/sync-vm", c.grant)
		if (err == nil) != c.ok || c.ok && answer.BootID != bootID() {
			t.Errorf("%s: %+v, %v", name, answer, err)
		}
	}
}

// The agent of the destination may be restarting, for example for an update.
func TestSyncOnDestinationWaitsForTheAgent(t *testing.T) {
	poll, retry := migrationPoll, destinationSyncRetry
	migrationPoll, destinationSyncRetry = time.Millisecond, 5*time.Second
	t.Cleanup(func() { migrationPoll, destinationSyncRetry = poll, retry })
	var asked atomic.Int32
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) < 3 {
			panic(http.ErrAbortHandler)
		}
		_ = json.NewEncoder(w).Encode(grantAnswer{BootID: "b"})
	}))
	address := strings.TrimPrefix(dest.URL, "http://")
	err := syncOnDestination(context.Background(), address, "g", "b")
	dest.Close()
	if got := asked.Load(); err != nil || got != 3 {
		t.Errorf("asked %d times: %v", got, err)
	}
	destinationSyncRetry = 0
	if err := syncOnDestination(context.Background(), address, "g", "b"); err == nil {
		t.Error("no error without an agent")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	destinationSyncRetry = time.Hour
	if err := syncOnDestination(ctx, address, "g", "b"); err == nil {
		t.Error("no error after cancelling")
	}
}
