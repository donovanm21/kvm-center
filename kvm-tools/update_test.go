package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"kvm-center/internal/downloadkey"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// updateServer answers like the control plane, or like somebody in its place.
type updateServer struct {
	*httptest.Server
	key       ed25519.PrivateKey
	rotations []downloadkey.Rotation
	binary    []byte
	manifest  *downloadkey.Manifest // nil: signed with key
	offer     bool
	downloads int
}

func newUpdateServer(t *testing.T) *updateServer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &updateServer{key: key, binary: []byte("new kvm-tools")}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/migrations/grant-pubkey", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"pubkey_hex": hex.EncodeToString(s.key.Public().(ed25519.PublicKey)), "rotations": s.rotations})
	})
	mux.HandleFunc("/api/guest-telemetry", func(w http.ResponseWriter, _ *http.Request) {
		reply := map[string]any{"status": "ok"}
		if s.offer {
			reply["update_url"] = s.URL + "/binary"
		}
		json.NewEncoder(w).Encode(reply)
	})
	mux.HandleFunc("/downloads/"+updateName()+".sig", func(w http.ResponseWriter, _ *http.Request) {
		m := s.manifest
		if m == nil {
			digest := sha256.Sum256(s.binary)
			signed := downloadkey.SignManifest(func(b []byte) []byte { return ed25519.Sign(s.key, b) }, updateName(), digest[:])
			m = &signed
		}
		json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("/binary", func(w http.ResponseWriter, _ *http.Request) { s.downloads++; w.Write(s.binary) })
	s.Server = httptest.NewTLSServer(mux)
	t.Cleanup(s.Close)
	return s
}

func useKeyFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server-key")
	old, client := serverKeyPath, httpClient
	serverKeyPath = func() (string, error) { return path, nil }
	initHTTPClient("https://")
	t.Cleanup(func() { serverKeyPath, httpClient = old, client })
	return path
}

func TestUpdateFromTheKnownServer(t *testing.T) {
	useKeyFile(t)
	s := newUpdateServer(t)
	rememberServerKey(s.URL)
	path := filepath.Join(t.TempDir(), "kvm-tools.new")
	if err := downloadUpdate(s.URL, s.URL+"/binary", path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "new kvm-tools" {
		t.Fatalf("stored %q", b)
	}

	// The server changes its key twice while the guest is away.
	for range 2 {
		pub, next, _ := ed25519.GenerateKey(nil)
		s.rotations = append(s.rotations, downloadkey.SignRotation(s.key, pub))
		s.key = next
	}
	if err := downloadUpdate(s.URL, s.URL+"/binary", path); err != nil {
		t.Fatal("after key changes:", err)
	}
	if key, err := knownServerKey(); err != nil || !key.Equal(s.key.Public()) {
		t.Fatal("the current key was not stored:", err)
	}
}

// slowLine sends the binary in two halves with a pause between them.
type slowLine struct {
	http.RoundTripper
	pause time.Duration
}

func (l slowLine) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := l.RoundTripper.RoundTrip(r)
	if err != nil || r.URL.Path != "/binary" {
		return resp, err
	}
	all, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	reader, writer := io.Pipe()
	resp.Body = reader
	go func() {
		writer.Write(all[:len(all)/2])
		select {
		case <-time.After(l.pause):
			writer.Write(all[len(all)/2:])
			writer.Close()
		case <-r.Context().Done():
			writer.CloseWithError(r.Context().Err())
		}
	}()
	return resp, err
}

// handled answers from the handler, without a network, which synctest cannot wait for.
type handled struct{ http.Handler }

func (h handled) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

// Many guests can share a slow line, and the server offers a version only once.
func TestUpdateOverASlowLine(t *testing.T) {
	useKeyFile(t)
	s := newUpdateServer(t)
	rememberServerKey(s.URL)
	path := filepath.Join(t.TempDir(), "kvm-tools.new")
	synctest.Test(t, func(t *testing.T) {
		httpClient = &http.Client{Timeout: 10 * time.Second, Transport: slowLine{handled{s.Config.Handler}, 9 * time.Minute}}
		if err := downloadUpdate(s.URL, s.URL+"/binary", path); err != nil {
			t.Fatal(err)
		}
	})
	if b, _ := os.ReadFile(path); string(b) != "new kvm-tools" {
		t.Fatalf("stored %q", b)
	}
}

func TestForgedUpdatesAreRefused(t *testing.T) {
	keyFile := useKeyFile(t)
	real, forged := newUpdateServer(t), newUpdateServer(t)
	rememberServerKey(real.URL)
	stored, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "kvm-tools.new")
	refused := func(name string) {
		t.Helper()
		if err := downloadUpdate(forged.URL, forged.URL+"/binary", path); err == nil {
			t.Errorf("%s: installed", name)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s: the refused file is still there", name)
		}
		if b, _ := os.ReadFile(keyFile); string(b) != string(stored) {
			t.Fatalf("%s: the stored key changed", name)
		}
	}
	refused("own key")

	forged.binary = []byte("malware")
	digest := sha256.Sum256(real.binary)
	m := downloadkey.SignManifest(func(b []byte) []byte { return ed25519.Sign(real.key, b) }, updateName(), digest[:])
	forged.manifest = &m
	refused("signature of another file")

	forged.manifest = nil
	pub := forged.key.Public().(ed25519.PublicKey)
	r := downloadkey.SignRotation(forged.key, pub)
	r.Old = hex.EncodeToString(real.key.Public().(ed25519.PublicKey))
	forged.rotations = []downloadkey.Rotation{r}
	refused("forged key change")

	rememberServerKey(forged.URL) // a later contact does not replace the key
	refused("later contact")

	os.WriteFile(keyFile, []byte("damaged"), 0o600)
	stored = []byte("damaged")
	rememberServerKey(forged.URL)
	refused("damaged key file")
}

// The way of the attack: the answer to a report names an update.
func TestReportDoesNotInstallAForgedUpdate(t *testing.T) {
	useKeyFile(t)
	real, forged := newUpdateServer(t), newUpdateServer(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	send(real.URL, "11111111-1111-4111-8111-111111111111")
	forged.offer = true
	send(forged.URL, "11111111-1111-4111-8111-111111111111") // the old code ends the process here
	if after, err := os.Stat(exe); err != nil || !os.SameFile(before, after) {
		t.Fatal("the running program was replaced")
	}
	if forged.downloads != 1 {
		t.Fatalf("%d downloads, the check was not reached", forged.downloads)
	}
}
