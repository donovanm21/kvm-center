package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// fakeServer answers like kvm-center and records what kvmctl asked for.
func fakeServer(t *testing.T) (requests *[]*http.Request, commands *[]map[string]any) {
	t.Helper()
	requests, commands = new([]*http.Request), new([]map[string]any)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*requests = append(*requests, r)
		switch r.URL.Path {
		case "/api/vms":
			_, _ = w.Write([]byte(`[{"uuid":"u1","name":"web & db #1","host_id":"hv 1"}]`))
		case "/api/hosts":
			_, _ = w.Write([]byte(`[{"id":"hv2","ip":"192.0.2.2"}]`))
		case "/api/command":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			*commands = append(*commands, body)
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := saveConfig(Config{Server: srv.URL, Token: "kvmc_test.secret"}); err != nil {
		t.Fatal(err)
	}
	return requests, commands
}

func TestNamesReachTheServerUnchanged(t *testing.T) {
	requests, _ := fakeServer(t)
	if code := cmdSnapshot([]string{"list", "u1"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	q := (*requests)[len(*requests)-1].URL.Query()
	if q.Get("vm") != "web & db #1" || q.Get("host") != "hv 1" {
		t.Errorf("snapshot list asked for %v", q)
	}
	if code := cmdVMs([]string{"--host", "a&b"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if q := (*requests)[len(*requests)-1].URL.Query(); q.Get("host") != "a&b" {
		t.Errorf("vms asked for %v", q)
	}
}

func TestMigrateDoesNotGuessTheMode(t *testing.T) {
	_, commands := fakeServer(t)
	for _, args := range [][]string{
		{"migrate", "u1", "--to", "hv2", "--mode", "ofline"},
		{"migrate", "u1", "--to", "hv2", "offline"},
		{"migrate", "u1", "--to", "hv2", "--mode", "offline", "--copy-storage"},
		{"migrate", "u1", "--to", "hv2", "--discard-snapshots"},
	} {
		if code := cmdVM(args); code == 0 || len(*commands) != 0 {
			t.Errorf("%v: exit %d, sent %v", args, code, *commands)
		}
	}
	for mode, action := range map[string]string{"live": "MIGRATE", "offline": "OFFLINE_MIGRATE"} {
		if code := cmdVM([]string{"migrate", "u1", "--to", "hv2", "--mode", mode}); code != 0 {
			t.Fatalf("%s: exit %d", mode, code)
		}
		if got := (*commands)[len(*commands)-1]["action"]; got != action {
			t.Errorf("%s sent %v", mode, got)
		}
	}
}

// The affinity rules of the server know a VM only by its UUID in small letters.
func TestCommandsUseTheUUIDOfTheServer(t *testing.T) {
	_, commands := fakeServer(t)
	if code := cmdVM([]string{"migrate", "U1", "--to", "hv2"}); code != 0 {
		t.Fatalf("migrate: exit %d", code)
	}
	if code := cmdSnapshot([]string{"create", "U1"}); code != 0 {
		t.Fatalf("snapshot: exit %d", code)
	}
	for _, sent := range *commands {
		if sent["vm_uuid"] != "u1" {
			t.Errorf("%v was sent with the UUID %v", sent["action"], sent["vm_uuid"])
		}
	}
}

// The server gives a live migration 30 minutes before it answers.
func TestCommandsOutwaitTheServer(t *testing.T) {
	if got := apiTimeout("/api/command"); got <= 30*time.Minute {
		t.Errorf("commands wait %v", got)
	}
	if got := apiTimeout("/api/vms"); got > 2*time.Minute {
		t.Errorf("reads wait %v", got)
	}
}

func TestNoCommandIgnoresArguments(t *testing.T) {
	_, commands := fakeServer(t)
	for _, args := range [][]string{{"stop", "u1", "u2"}, {"start", "u1", "--force"}} {
		if code := cmdVM(args); code == 0 || len(*commands) != 0 {
			t.Errorf("vm %v: exit %d, sent %v", args, code, *commands)
		}
	}
	for _, args := range [][]string{{"create", "u1", "before-update"}, {"list", "u1", "u2"}} {
		if code := cmdSnapshot(args); code == 0 || len(*commands) != 0 {
			t.Errorf("snapshot %v: exit %d, sent %v", args, code, *commands)
		}
	}
	for name, run := range map[string]func([]string) int{"hosts": cmdHosts, "vms": cmdVMs, "whoami": cmdWhoami} {
		if run([]string{"hv1"}) == 0 || run(nil) != 0 {
			t.Errorf("%s: wrong exit code", name)
		}
	}
	if code := cmdVM([]string{"stop", "u1"}); code != 0 || len(*commands) != 1 {
		t.Errorf("vm stop: exit %d, sent %v", code, *commands)
	}
}

func TestConfigRefusesArgumentsItWouldIgnore(t *testing.T) {
	fakeServer(t)
	if code := cmdConfig([]string{"set-server", "https://other.example"}); code == 0 {
		t.Error("reported success without changing anything")
	}
	if code := cmdConfig(nil); code != 0 {
		t.Errorf("plain config: exit %d", code)
	}
}

func TestSavingTightensAnExistingConfig(t *testing.T) {
	fakeServer(t)
	if err := os.Chmod(configPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig(Config{Server: "https://kvm.example", Token: "kvmc_new.secret"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(configPath())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(configPath())
	if info.Mode().Perm() != 0o600 || !strings.Contains(string(b), "kvmc_new") {
		t.Errorf("mode %v", info.Mode())
	}
}

func TestAnAnswerThatIsCutOffIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte(`[{"uuid":"u1"}`))
	}))
	defer srv.Close()
	out, err := apiCall(Config{Server: srv.URL, Token: "kvmc_test.secret"}, "GET", "/api/vms", nil)
	if err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("answer %q, error %v", out, err)
	}
}
