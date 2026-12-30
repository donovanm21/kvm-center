package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestScreenshotVMNames(t *testing.T) {
	dir := t.TempDir()
	// Writes a picture only for a VM that the stand-in knows.
	virsh := `#!/bin/sh
[ "$1 $2 $4" = "screenshot --file --" ] || exit 1
case $5 in web|web.example.com|a..b) printf '\211PNG' >"$3" ;; *) exit 1 ;; esac
`
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(virsh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	for name, want := range map[string]int{
		"web": http.StatusOK, "web.example.com": http.StatusOK, "a..b": http.StatusOK,
		"unknown": http.StatusNoContent, "": http.StatusBadRequest, "a/b": http.StatusBadRequest,
	} {
		w := httptest.NewRecorder()
		handleVMScreenshot(w, httptest.NewRequest(http.MethodGet, "/screenshot/"+name, nil))
		if w.Code != want {
			t.Errorf("%q: status %d, want %d (%s)", name, w.Code, want, w.Body)
		}
	}
}

// A VM whose monitor hangs answers nothing. Every open page asks every few
// seconds, and libvirt has only a limited number of workers for all of them.
func TestScreenshotOfAHangingVM(t *testing.T) {
	dir := t.TempDir()
	virsh := "#!/bin/sh\necho started >>" + dir + "/calls\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(virsh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	old := vmTimeout
	vmTimeout = 500 * time.Millisecond
	t.Cleanup(func() { vmTimeout = old })
	var wg sync.WaitGroup
	began := time.Now()
	for range 10 {
		wg.Go(func() {
			w := httptest.NewRecorder()
			handleVMScreenshot(w, httptest.NewRequest(http.MethodGet, "/screenshot/hangs", nil))
			if w.Code != http.StatusNoContent {
				t.Errorf("status %d", w.Code)
			}
		})
	}
	wg.Wait()
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if n := strings.Count(string(calls), "\n"); n != 1 || time.Since(began) > 10*time.Second {
		t.Errorf("%d processes, %s", n, time.Since(began))
	}
}

func TestScreenshotSize(t *testing.T) {
	picture := func(header string, pixels int) error {
		_, err := ppmToPNG(append([]byte(header), make([]byte, 3*pixels)...))
		return err
	}
	data, err := ppmToPNG([]byte("P6\n# QEMU\n2 1\n255\n\x01\x02\x03\n\xfe\xff"))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds() != image.Rect(0, 0, 2, 1) || img.At(0, 0) != (color.RGBA{1, 2, 3, 255}) || img.At(1, 0) != (color.RGBA{10, 254, 255, 255}) {
		t.Errorf("the picture is %v, %v", img, err)
	}
	for _, header := range []string{"P6\n2 4\n255\n", "P6\n200000 200000\n255\n", "P6\n4611686018427387904 4\n255\n", "P6\n-2 -3\n255\n", "P6\n0 6\n255\n"} {
		if err := picture(header, 6); err == nil {
			t.Errorf("%q was accepted", header)
		}
	}

	dir := t.TempDir()
	virsh := `#!/bin/sh
printf 'P6\n8192 8192\n255\n' >"$3"; truncate -s 201326609 "$3"
`
	if err := os.WriteFile(filepath.Join(dir, "virsh"), []byte(virsh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if _, err := captureVMScreenshot("large"); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("a picture of 192 MiB: %v", err)
	}
}
