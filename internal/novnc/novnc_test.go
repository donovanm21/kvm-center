package novnc

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strings"
	"testing"
)

// packageSum was taken from the files of the npm package @novnc/novnc 1.4.0,
// whose archive matches the integrity value of the npm registry:
// sha512-kW6ALMc5BuH08e/ond/I1naYcfjc19JYMN1EdtmgjjjzPGCjW8fMtVM3MwM6q7YLRjPlQ3orEvoKMgSS7RkEVQ==
const packageSum = "5a2d9eda84504be3bd0402e52b7ec6827fd584c01c1fe66a95f09866faa23f33"

func TestFilesAreUnmodified(t *testing.T) {
	sum := sha256.New()
	err := fs.WalkDir(embedded, "package", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := embedded.ReadFile(name)
		fmt.Fprintf(sum, "%s %x\n", name, sha256.Sum256(content))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sum.Sum(nil)); got != packageSum {
		t.Errorf("sum of the files = %s, want %s", got, packageSum)
	}
}

func get(t *testing.T, target string) (*http.Response, string) {
	t.Helper()
	w := httptest.NewRecorder()
	Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	body, err := io.ReadAll(w.Result().Body)
	if err != nil {
		t.Fatal(err)
	}
	return w.Result(), string(body)
}

var imports = regexp.MustCompile(`(?m)^(?:import|export|\}).*?from\s+["']([^"']+)["']|^import\s+["']([^"']+)["']|\bimport\(["']([^"']+)["']\)`)

// TestScriptNeedsNoOtherServer follows the imports like a browser.
func TestScriptNeedsNoOtherServer(t *testing.T) {
	seen := map[string]bool{}
	var load func(target string)
	load = func(target string) {
		if seen[target] {
			return
		}
		seen[target] = true
		res, body := get(t, target)
		if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") {
			t.Errorf("%s: status %d, type %q", target, res.StatusCode, res.Header.Get("Content-Type"))
			return
		}
		for _, match := range imports.FindAllStringSubmatch(body, -1) {
			name := match[1] + match[2] + match[3]
			if !strings.HasPrefix(name, "./") && !strings.HasPrefix(name, "../") {
				t.Errorf("%s imports %q, which is not next to it", target, name)
				continue
			}
			load(path.Join(path.Dir(target), name))
		}
	}
	load(Script)
	if len(seen) < 30 {
		t.Errorf("found only %d scripts: %v", len(seen), seen)
	}
	if !seen[Path+"vendor/pako/lib/zlib/inflate.js"] {
		t.Error("the import of pako was not found")
	}
}

func TestOnlyScriptsAreServed(t *testing.T) {
	for _, target := range []string{Path, Path + "core/", Path + "core", Path + "package.json", Path + "core/missing.js", Path + "../novnc.go"} {
		if res, _ := get(t, target); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d", target, res.StatusCode)
		}
	}
}
