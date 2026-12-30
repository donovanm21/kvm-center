package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"kvm-center/internal/downloadkey"
	"kvm-center/internal/durable"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// An update replaces the program that runs as root, and by default the TLS
// certificate of the server is not checked. So the signature of the server
// decides, by a key kept from the first contact after installation.

// maxUpdateSize is far above the size of a real binary (about 15 MB).
const maxUpdateSize = 256 << 20

// updateDownloadTime is long because many guests can share one slow line, and
// the server offers each version only once.
const updateDownloadTime = 10 * time.Minute

// serverKeyPath is a file next to the binary: whoever can write there can
// replace the binary anyway. The installers remove it, which trusts the server
// anew. A variable for tests.
var serverKeyPath = func() (string, error) {
	exe, err := os.Executable()
	return filepath.Join(filepath.Dir(exe), "server-key"), err
}

func knownServerKey() (ed25519.PublicKey, error) {
	path, err := serverKeyPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := downloadkey.ParseKey(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return key, nil
}

func saveServerKey(key ed25519.PublicKey) error {
	path, err := serverKeyPath()
	if err != nil {
		return err
	}
	if err := durable.WriteFile(path+".new", []byte(hex.EncodeToString(key)+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// rememberServerKey keeps the key of the server unless one is known already.
// It runs before each report, not when an update arrives: the first contact
// belongs to the installation, a forged update may come at any later time.
func rememberServerKey(serverURL string) {
	if _, err := knownServerKey(); !errors.Is(err, os.ErrNotExist) {
		return // known, or unreadable: never replaced silently
	}
	key, _, err := fetchServerKey(serverURL)
	if err == nil {
		err = saveServerKey(key)
	}
	if err != nil {
		log.Printf("kvm-tools: server key not stored, updates are refused until it is: %v", err)
		return
	}
	log.Printf("kvm-tools: updates must be signed by server key %x…", key[:8])
}

func fetchServerKey(serverURL string) (ed25519.PublicKey, []downloadkey.Rotation, error) {
	var reply struct {
		Pubkey    string                 `json:"pubkey_hex"`
		Rotations []downloadkey.Rotation `json:"rotations"`
	}
	if err := getJSON(serverURL, "/api/migrations/grant-pubkey", &reply); err != nil {
		return nil, nil, err
	}
	key, err := downloadkey.ParseKey(reply.Pubkey)
	return key, reply.Rotations, err
}

func getJSON(serverURL, path string, v any) error {
	resp, err := httpClient.Get(strings.TrimRight(serverURL, "/") + path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: status %d", path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

// updateName is the name of this program on the server.
func updateName() string {
	name := "kvm-tools-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// downloadUpdate stores the file at url as path if the server signed it as a
// kvm-tools binary for this platform. After an error there is no file.
func downloadUpdate(serverURL, url, path string) (err error) {
	key, err := knownServerKey()
	if err != nil {
		return fmt.Errorf("the key of the server is not known: %w", err)
	}
	var manifest downloadkey.Manifest
	if err := getJSON(serverURL, "/downloads/"+updateName()+".sig", &manifest); err != nil {
		return fmt.Errorf("signature: %w", err)
	}

	// The download may use another host than the server (KVM_TOOLS_BINARY_URL).
	// Its timeout is longer because binaries are bigger than JSON.
	client := *httpClient
	client.Timeout = updateDownloadTime
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download status %d", resp.StatusCode)
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create tmp: %w", err)
	}
	defer func() {
		if err != nil {
			out.Close()
			os.Remove(path)
		}
	}()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(resp.Body, maxUpdateSize+1))
	if err != nil {
		return fmt.Errorf("write tmp: %w", err)
	}
	if n > maxUpdateSize {
		return errors.New("the download is too large")
	}
	if err = durable.Close(out, nil); err != nil {
		return fmt.Errorf("close tmp: %w", err)
	}
	digest := hash.Sum(nil)
	if err = manifest.Check(key, updateName(), digest); err != nil {
		// The server may have a new key since the last update.
		current, rotations, keyErr := fetchServerKey(serverURL)
		if keyErr != nil {
			return fmt.Errorf("%w (and its current key: %v)", err, keyErr)
		}
		if current, keyErr = downloadkey.Follow(key, current, rotations); keyErr != nil {
			return fmt.Errorf("%w (%v)", err, keyErr)
		}
		if err = manifest.Check(current, updateName(), digest); err != nil {
			return err
		}
		if err = saveServerKey(current); err != nil {
			return fmt.Errorf("store the new server key: %w", err)
		}
	}
	if err = os.Chmod(path, 0o755); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}
	return nil
}
