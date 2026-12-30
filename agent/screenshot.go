package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// handleVMScreenshot returns a PNG snapshot of the VM's current console
// framebuffer (GET /screenshot/<vmname>). Calls `virsh screenshot`, which
// writes a PPM by default; we convert to PNG in-process so the browser
// can render it without any host-side ImageMagick / ffmpeg dependency.
//
// Cached for screenshotTTL so the dashboard polling loop doesn't hammer
// libvirt — every ten-second refresh per visible VM is plenty, and
// grabbing a fresh framebuffer costs a QMP round-trip on the host.

const screenshotTTL = 8 * time.Second

// maxScreenshot has room for an uncompressed 8K picture. The guest chooses the
// size of its screen, and the picture is converted in memory.
const maxScreenshot = 100 << 20

// screenshotEntry is the last picture of one VM. Its lock is held while a new
// one is taken: when libvirt or the VM hangs, everybody waits for one virsh.
type screenshotEntry struct {
	sync.Mutex
	png     []byte
	takenAt time.Time
	err     error // cached negative result (VM stopped, no display, etc.)
}

var (
	screenshotMu    sync.Mutex
	screenshotCache = map[string]*screenshotEntry{}
)

func handleVMScreenshot(w http.ResponseWriter, r *http.Request) {
	vmName := strings.TrimPrefix(r.URL.Path, "/screenshot/")
	vmName = strings.TrimSpace(vmName)
	if vmName == "" || strings.Contains(vmName, "/") {
		http.Error(w, "invalid vm name", http.StatusBadRequest)
		return
	}
	img, err := getVMScreenshot(vmName)
	if err != nil {
		// 204 rather than 500 — makes the UI's fallback path trivial
		// (no error banner, just the icon placeholder).
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-cache, max-age=0")
	w.Write(img)
}

func getVMScreenshot(vmName string) ([]byte, error) {
	screenshotMu.Lock()
	e := screenshotCache[vmName]
	if e == nil {
		e = &screenshotEntry{}
		screenshotCache[vmName] = e
	}
	screenshotMu.Unlock()

	e.Lock()
	defer e.Unlock()
	if e.takenAt.IsZero() || time.Since(e.takenAt) >= screenshotTTL {
		e.png, e.err = captureVMScreenshot(vmName)
		e.takenAt = time.Now()
	}
	return e.png, e.err
}

func captureVMScreenshot(vmName string) ([]byte, error) {
	lookup, stop := context.WithTimeout(context.Background(), vmTimeout)
	defer stop()
	vmName, err := vmRef(lookup, vmName)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp("", "kvm-screenshot-*.img")
	if err != nil {
		return nil, err
	}
	path := tmp.Name()
	tmp.Close()
	defer os.Remove(path)

	ctx, cancel := context.WithTimeout(context.Background(), vmTimeout)
	defer cancel()
	if _, err := virshRead(ctx, "screenshot", "--file", path, "--", vmName); err != nil {
		return nil, err
	}
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if info.Size() > maxScreenshot {
		return nil, fmt.Errorf("the screenshot is larger than %d MiB", maxScreenshot>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < 2 {
		return nil, errors.New("empty screenshot")
	}
	// Already PNG? (newer libvirt + qemu produce PNG directly.)
	if bytes.HasPrefix(data, []byte("\x89PNG")) {
		return data, nil
	}
	// PPM "P6" binary. Convert in-process.
	if bytes.HasPrefix(data, []byte("P6")) {
		return ppmToPNG(data)
	}
	// Unknown format — log once and give up.
	n := 8
	if len(data) < n {
		n = len(data)
	}
	log.Printf("screenshot: unknown format from virsh (header %x…) for VM %q", data[:n], vmName)
	_ = filepath.Base(path) // keep filepath import live for future expansion
	return nil, errors.New("unsupported screenshot format")
}

// ppmToPNG converts a binary P6 PPM to PNG. P6 layout is:
//
//	"P6\n<width> <height>\n<maxval>\n<raw RGB bytes>"
//
// with any amount of whitespace (including comments starting with #)
// between the header tokens.
func ppmToPNG(data []byte) ([]byte, error) {
	r := bytes.NewReader(data)
	magic, err := readToken(r)
	if err != nil || magic != "P6" {
		return nil, errors.New("not a P6 PPM")
	}
	wStr, err := readToken(r)
	if err != nil {
		return nil, err
	}
	hStr, err := readToken(r)
	if err != nil {
		return nil, err
	}
	mStr, err := readToken(r)
	if err != nil {
		return nil, err
	}
	width, err := strconv.Atoi(wStr)
	if err != nil {
		return nil, err
	}
	height, err := strconv.Atoi(hStr)
	if err != nil {
		return nil, err
	}
	maxVal, err := strconv.Atoi(mStr)
	if err != nil {
		return nil, err
	}
	// readToken has consumed the single whitespace byte after maxval.
	if maxVal > 255 {
		return nil, errors.New("16-bit PPM not supported")
	}
	if width <= 0 || height <= 0 || width > r.Len() || height > r.Len() || width*height > r.Len()/3 {
		return nil, errors.New("the PPM is shorter than its header says")
	}
	pixels := make([]byte, width*height*3)
	if _, err := io.ReadFull(r, pixels); err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			i := (y*width + x) * 3
			img.Set(x, y, color.RGBA{pixels[i], pixels[i+1], pixels[i+2], 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readToken(r *bytes.Reader) (string, error) {
	var sb strings.Builder
	for {
		b, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		// Skip leading whitespace / comments.
		if sb.Len() == 0 {
			if b == '#' {
				for {
					cb, err := r.ReadByte()
					if err != nil {
						return "", err
					}
					if cb == '\n' {
						break
					}
				}
				continue
			}
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
				continue
			}
		}
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			return sb.String(), nil
		}
		sb.WriteByte(b)
	}
}
