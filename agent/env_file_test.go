package main

import (
	"encoding/pem"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// unsetForTest removes a variable and restores it after the test.
func unsetForTest(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
}

func writeForTest(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAgentEnvFile(t *testing.T) {
	unsetForTest(t, "KVM_CENTER_SERVER", "KVM_CENTER_AGENT_PORT", "KVM_TEST_QUOTED", "KVM_TEST_SINGLE", "KVM_TEST_EXPORT", "KVM_TEST_EMPTY")
	t.Setenv("KVM_TEST_PRESET", "service")
	path := writeForTest(t, "agent.env", "\ufeff# comment\r\n; another\r\n\r\n"+
		"KVM_CENTER_SERVER=https://file.example:8190\r\n"+
		"  KVM_CENTER_AGENT_PORT = 9090 \n"+
		"KVM_TEST_QUOTED=\"two words=1\"\n"+
		"KVM_TEST_SINGLE='x'\n"+
		"export KVM_TEST_EXPORT=y\n"+
		"KVM_TEST_EMPTY=\n"+
		"KVM_TEST_PRESET=file\n"+
		"synthetic-password\n")
	notes, err := loadAgentEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"KVM_CENTER_SERVER": "https://file.example:8190", "KVM_CENTER_AGENT_PORT": "9090",
		"KVM_TEST_QUOTED": "two words=1", "KVM_TEST_SINGLE": "x", "KVM_TEST_EXPORT": "y",
		"KVM_TEST_EMPTY": "", "KVM_TEST_PRESET": "service",
	} {
		if got := os.Getenv(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	all := strings.Join(notes, "\n")
	if !strings.Contains(all, "line 11 is not KEY=VALUE") || !strings.Contains(all, "KVM_TEST_PRESET is already set") {
		t.Errorf("notes: %s", all)
	}
	if strings.Contains(all, "synthetic-password") || strings.Contains(all, "file.example") {
		t.Errorf("the log repeats contents of the file: %s", all)
	}

	// The command line wins; what it does not name comes from the file.
	flags := flag.NewFlagSet("agent", flag.ContinueOnError)
	server := flags.String("server", "https://default:8190", "")
	port := flags.Int("port", 8081, "")
	if err := flags.Parse([]string{"-server", "https://unit.example:8190"}); err != nil {
		t.Fatal(err)
	}
	applyAgentEnvFile(path, flags, server, port)
	if *server != "https://unit.example:8190" || *port != 9090 {
		t.Errorf("server=%s port=%d", *server, *port)
	}

	if notes, err := loadAgentEnvFile(filepath.Join(t.TempDir(), "missing")); err != nil || notes != nil {
		t.Errorf("missing file: %v %v", notes, err)
	}
	if _, err := loadAgentEnvFile(t.TempDir()); err == nil {
		t.Error("an unreadable file must be an error: it may ask for certificate checks")
	}
}

// The settings of deployment.md, in the file it names, decide which servers
// the agent talks to.
func TestAgentEnvFileTurnsOnCertificateChecks(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	ca := writeForTest(t, "ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	empty := writeForTest(t, "empty.pem", "nothing\n")

	reset := func() {
		tlsTrustOnce, tlsTrustPool, tlsTrustVerify, tlsTrustFault = sync.Once{}, nil, false, nil
	}
	t.Cleanup(reset)
	for _, c := range []struct {
		name, file      string
		accepted, fault bool
	}{
		{"no setting", "", true, false},
		{"unknown CA", "KVM_CENTER_AGENT_VERIFY_TLS=1\n", false, false},
		{"right CA", "KVM_CENTER_AGENT_VERIFY_TLS=1\nKVM_CENTER_SERVER_CA=" + ca + "\n", true, false},
		{"missing CA file", "KVM_CENTER_AGENT_VERIFY_TLS=1\nKVM_CENTER_SERVER_CA=" + ca + ".gone\n", false, true},
		{"CA file without certificates", "KVM_CENTER_AGENT_VERIFY_TLS=1\nKVM_CENTER_SERVER_CA=" + empty + "\n", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			unsetForTest(t, "KVM_CENTER_AGENT_VERIFY_TLS", "KVM_CENTER_SERVER_CA")
			reset()
			if _, err := loadAgentEnvFile(writeForTest(t, "agent.env", c.file)); err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Transport: &http.Transport{TLSClientConfig: agentServerTLSConfig()}}
			resp, err := client.Get(srv.URL)
			if err == nil {
				resp.Body.Close()
			}
			if (err == nil) != c.accepted {
				t.Errorf("accepted=%v, want %v (%v)", err == nil, c.accepted, err)
			}
			if (tlsTrustFault != nil) != c.fault {
				t.Errorf("fault %v, want one: %v", tlsTrustFault, c.fault)
			}
		})
	}
}
