package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"kvm-center/internal/models"
)

// The other host must be checked against the list from the server, whoever
// starts ssh: the agent, scp, or libvirt with the command in the URI.
func TestMigrationsCheckTheHostKey(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh here:", err)
	}
	t.Cleanup(func() { setSSHStrict(false) })
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for strict, want := range map[bool][]string{
		false: {"stricthostkeychecking accept-new", "userknownhostsfile " + home + "/.ssh/known_hosts " + knownHostsPath},
		true:  {"stricthostkeychecking true", "userknownhostsfile " + knownHostsPath},
	} {
		setSSHStrict(strict)
		uri, done, err := migrationURI("192.0.2.7", "ssh")
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(uri)
		if err != nil || u.Scheme != "qemu+ssh" || u.User.Username() != migratorUser || u.Host != "192.0.2.7" || u.Query().Get("keyfile") != migratorKey || u.Query().Has("no_verify") {
			t.Errorf("%s %v", uri, err)
		}
		ssh := u.Query().Get("command")
		for name, args := range map[string][]string{
			"agent":   sshCommand("192.0.2.7", "true").Args,
			"libvirt": {ssh, "-i", migratorKey, "-o", "StrictHostKeyChecking=no", "--", "192.0.2.7"},
		} {
			// -G prints the settings that ssh would use, here without those of
			// this computer.
			out, err := exec.Command(args[0], append([]string{"-G", "-F", "/dev/null"}, args[1:]...)...).CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v %s", name, err, out)
			}
			for _, line := range append(want, "batchmode yes") {
				if !strings.Contains(string(out), line+"\n") {
					t.Errorf("%s, strict %v: no %q in\n%s", name, strict, line, out)
				}
			}
		}
		if done(); strings.Contains(ssh, "/") {
			if _, err := os.Stat(ssh); !os.IsNotExist(err) {
				t.Error("left behind:", ssh, err)
			}
		}
	}
	if uri, _, err := migrationURI("192.0.2.7", "tls"); err != nil || uri != "qemu+tls://192.0.2.7/system" {
		t.Error(uri, err)
	}
}

func TestMigrationURIsWithIPv6(t *testing.T) {
	for _, transport := range []string{"tls", "ssh"} {
		uri, done, err := migrationURI("2001:db8::7", transport)
		if err != nil {
			t.Fatal(err)
		}
		done()
		if u, err := url.Parse(uri); err != nil || u.Host != "[2001:db8::7]" || u.Path != "/system" {
			t.Errorf("%s: %s %v", transport, uri, err)
		}
	}
}

func TestLiveMigrationOverSSHUsesTheHostKeyCheck(t *testing.T) {
	newFakeHosts(t).addVM("src", "web", fakeUUID, "running", "qcow2", "guest data")
	t.Cleanup(func() { setSSHStrict(false) })
	var program string
	w := httptest.NewRecorder()
	handleMigrateWithChecks(w, models.CommandRequest{Action: "MIGRATE", VMName: "web", Params: map[string]string{"destination": "192.0.2.7", "migration_transport": "ssh", "strict_host_key": "yes"}}, "web",
		func(context.Context, string) (string, error) { return "running", nil }, func(string, string) error { return nil },
		func(args []string, _, _, _ string) ([]byte, error) {
			u, err := url.Parse(args[len(args)-1])
			if err != nil {
				return nil, err
			}
			data, err := os.ReadFile(u.Query().Get("command"))
			program = string(data)
			return nil, err
		})
	if w.Code != http.StatusOK || !strings.Contains(program, "'StrictHostKeyChecking=yes'") {
		t.Errorf("%d %s, ssh is started with %q", w.Code, w.Body, program)
	}
}
