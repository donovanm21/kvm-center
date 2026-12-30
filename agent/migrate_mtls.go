package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// randRead is a thin wrapper so the test variant can stub it.
var randRead = rand.Read

// Offline migration over qemu+tls:// (v5.11.6). Parallel to
// offlineMigrate() which still handles the SSH+scp path; dispatch is
// in startOfflineMigrate. When the operator pins keep_raw=true or
// either host isn't enrolled in the cluster CA, we fall back to the
// SSH path transparently.
//
// Trust model:
//   - All remote commands run over the libvirt remote API at
//     qemu+tls://<dest>/system. Mutual-cert auth; cluster CA trusts
//     both endpoints.
//   - Disk bytes flow through libvirtd's vol-upload stream (same
//     connection, no out-of-band scp).
//   - No kvm-migrator ssh keypair required on the hot path.
//
// Scope in v5.11.6:
//   - Targets the "default" storage pool on the destination. v5.11.7
//     adds an operator-selected pool via the advanced modal.
//   - keep_raw (raw→qcow2→raw round-trip) stays on the legacy path —
//     vol-upload alone can't convert formats mid-stream.

const defaultMTLSPool = "default"

func offlineMigrateMTLS(ctx context.Context, vmName, dest string, opts MTLSOptions) error {
	logStep := func(msg string) { log.Printf("offline-migrate-mtls %s→%s: %s", vmName, dest, msg) }
	uri := fmt.Sprintf("qemu+tls://%s/system", inURL(dest))
	dst, undo := tlsVirsh(ctx, uri), tlsVirsh(context.Background(), uri)
	pool := opts.TargetPool
	if pool == "" {
		// Operator didn't choose via the advanced modal. Prefer
		// "default", otherwise pick the first active pool reported
		// by libvirt. Keeps the happy path working on installs that
		// ship a non-default pool name (Rocky 9 typically has one
		// called "images").
		var err error
		if pool, err = pickDestinationPool(dst); err != nil {
			return fmt.Errorf("cannot list the storage pools of %s: %w", dest, err)
		}
		if pool == "" {
			return errors.New("no active storage pools on destination — create one or pick explicitly in the Advanced modal")
		}
	}
	finalVMName := opts.NewVMName
	if finalVMName == "" {
		finalVMName = vmName
	}
	info, err := dst("pool-info", pool)
	if err != nil {
		return fmt.Errorf("destination pool %q not reachable via %s: %w — verify the pool exists and is active on the destination (virsh pool-list), or pick a different pool in the Advanced modal", pool, uri, err)
	}
	// virsh describes inactive pools as well, but takes no volumes for them.
	if state := poolState(info); state != "running" && state != "degraded" {
		return fmt.Errorf("storage pool %q on %s is %s: start it there, or pick a different pool in the Advanced modal", pool, dest, cmp.Or(state, "in an unknown state"))
	}
	// The definition names each disk by its full path, so the pool's folder on
	// the destination must be known.
	poolXML, err := dst("pool-dumpxml", pool)
	if err != nil {
		return fmt.Errorf("pool-dumpxml %q on %s: %w", pool, dest, err)
	}
	poolPath := extractPoolPath(poolXML)
	if poolPath == "" {
		return fmt.Errorf("pool %q on %s has no <path> element in pool-dumpxml", pool, dest)
	}

	var created []string
	return offlineMove{
		vmName: vmName, finalName: finalVMName, log: logStep, discardSnapshots: opts.DiscardSnapshots,
		stopTimeout: migrationStopWait,
		dst:         dst, undo: undo,
		send: func(d migrationDisk, copyPath string) (migrationDisk, error) {
			size, err := sourceVirtualSize(d.Path, d.Format)
			if err != nil {
				return d, err
			}
			volume, err := createVolume(undo, pool, finalVMName+"-"+d.Dev, "qcow2", size)
			if err != nil {
				return d, err
			}
			created = append(created, volume)
			// vol-upload streams through libvirtd over the same connection.
			if err := uploadVolume(ctx, uri, pool, volume, copyPath); err != nil {
				return d, fmt.Errorf("vol-upload %s: %w", d.Dev, err)
			}
			return migrationDisk{d.Dev, poolPath + "/" + volume, "qcow2"}, nil
		},
		sendNVRAM: func(path string) (string, error) {
			fi, err := os.Stat(path)
			if err != nil {
				return "", err
			}
			volume, err := createVolume(undo, pool, finalVMName+"-nvram", "raw", uint64(fi.Size()))
			if err != nil {
				return "", err
			}
			created = append(created, volume)
			if err := uploadVolume(ctx, uri, pool, volume, path); err != nil {
				return "", fmt.Errorf("vol-upload: %w", err)
			}
			return poolPath + "/" + volume, nil
		},
		discard: func() {
			for _, volume := range created {
				_, _ = undo("vol-delete", "--pool", pool, volume)
			}
		},
		// Renaming keeps the UUID, so the UI's state for the VM (notes, guest
		// telemetry, console secret) follows it.
		edit: func(definition string) string {
			if finalVMName != vmName {
				definition = replaceDomainName(definition, finalVMName)
				logStep(fmt.Sprintf("renaming %s → %s on target", vmName, finalVMName))
			}
			if opts.RegenerateMAC {
				var n int
				definition, n = regenerateAllMACsCount(definition)
				logStep(fmt.Sprintf("regenerated %d MAC address(es)", n))
			}
			return definition
		},
		define: func(definition string) error {
			cmd := exec.CommandContext(ctx, "virsh", "-c", uri, "define", "/dev/stdin")
			cmd.Stdin = strings.NewReader(definition)
			_, err := outputOf(cmd)
			return err
		},
		sync: func([]string) error { return syncOnDestination(ctx, opts.DestAgent, opts.Grant, opts.DestBoot) },
	}.run(ctx)
}

// uploadVolume sends a file into a volume of the destination. When ctx is
// cancelled it ends the input of virsh, which then closes the stream properly.
// Killing virsh in the middle of a stream can stop the libvirtd of the
// destination for good: it waits for a lock of its own, and no command for any
// VM there is answered until it is restarted (seen with libvirt 11.10, about
// once in 40 times).
func uploadVolume(ctx context.Context, uri, pool, volume, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.CommandContext(ctx, "virsh", "-c", uri, "vol-upload", "--pool", pool, volume, "/dev/stdin")
	cmd.Stdin = &cancelReader{ctx, f}
	cmd.Cancel = func() error { return nil } // the input ends, see above
	cmd.WaitDelay = time.Minute              // and if the network is gone, virsh is killed after all
	_, err = outputOf(cmd)
	return err
}

// cancelReader ends when its context is cancelled.
type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *cancelReader) Read(p []byte) (int, error) {
	if c.ctx.Err() != nil {
		return 0, io.EOF
	}
	return c.r.Read(p)
}

// replaceDomainName swaps the first <name>…</name> element's text
// with newName. libvirt's domain XML places the domain name as the
// first top-level child of <domain>, so a string-level swap is both
// correct and safe against more complex inner elements further down.
func replaceDomainName(xmlStr, newName string) string {
	start := strings.Index(xmlStr, "<name>")
	if start < 0 {
		return xmlStr
	}
	end := strings.Index(xmlStr[start:], "</name>")
	if end < 0 {
		return xmlStr
	}
	return xmlStr[:start+len("<name>")] + newName + xmlStr[start+end:]
}

// regenerateAllMACs rewrites every <mac address="..."/> in the
// domain XML with a fresh locally-administered unicast MAC. libvirt
// emits single-quoted attributes from dumpxml but accepts either
// style on define — handle both here so we don't no-op on single-
// quote input (the common case for `virsh dumpxml`).
var macRegex = regexp.MustCompile(`(<mac\s+address\s*=\s*["'])([0-9A-Fa-f:]+)(["']\s*/>)`)

func regenerateAllMACs(xmlStr string) string {
	out, _ := regenerateAllMACsCount(xmlStr)
	return out
}

// regenerateAllMACsCount returns the rewritten XML along with the
// number of <mac/> elements replaced so the caller can log accurate
// counts (zero = probably a regex miss worth flagging).
func regenerateAllMACsCount(xmlStr string) (string, int) {
	n := 0
	out := macRegex.ReplaceAllStringFunc(xmlStr, func(m string) string {
		sub := macRegex.FindStringSubmatch(m)
		if len(sub) < 4 {
			return m
		}
		n++
		return sub[1] + randomLocalMAC() + sub[3]
	})
	return out, n
}

// randomLocalMAC returns a 52:54:00-prefixed MAC — libvirt's
// conventional KVM prefix — with the trailing three bytes random.
// Keeps the OUI consistent so ARP/DHCP infrastructure that keys off
// the QEMU prefix still matches.
func randomLocalMAC() string {
	var b [3]byte
	_, _ = randRead(b[:])
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", b[0], b[1], b[2])
}

// pickDestinationPool asks the destination libvirtd for its active
// storage pools and returns the best one for receiving a new volume.
// Preference: "default" > first active pool. Empty string when it has
// none. A destination that does not answer is an error, not "no pools".
func pickDestinationPool(dst virshFunc) (string, error) {
	// v5.27.3: `--state-running` was added in libvirt 4.0 but some
	// EL9 hosts still ship a virsh that rejects it ("doesn't support
	// option --state-running"). Plain `pool-list --name` already
	// returns active pools only; if an operator has inactive pools
	// they want to target, they pass them explicitly via the
	// Advanced modal.
	out, err := dst("pool-list", "--name")
	if err != nil {
		return "", err
	}
	var candidates []string
	for _, line := range strings.Split(out, "\n") {
		n := strings.TrimSpace(line)
		if n == "" {
			continue
		}
		if n == "default" {
			return n, nil
		}
		candidates = append(candidates, n)
	}
	if len(candidates) > 0 {
		return candidates[0], nil
	}
	return "", nil
}

// poolState finds the state in the answer of "virsh pool-info".
func poolState(info string) string {
	for _, line := range strings.Split(info, "\n") {
		if state, ok := strings.CutPrefix(line, "State:"); ok {
			return strings.TrimSpace(state)
		}
	}
	return ""
}

// extractPoolPath pulls the directory from a libvirt pool's dumpxml.
// Pool dumpxml has a single `<target><path>/some/dir</path></target>`
// block; we extract that one inner string. Returns "" if the document
// has no <path> element (e.g. a non-dir-backed pool, where vol-upload
// wouldn't have worked anyway).
func extractPoolPath(poolXML string) string {
	var pool struct {
		Path string `xml:"target>path"`
	}
	if err := xml.Unmarshal([]byte(poolXML), &pool); err != nil {
		return ""
	}
	return strings.TrimSpace(pool.Path)
}

// sourceVirtualSize returns the virtual size in bytes for a qcow2 or
// raw disk image by invoking `qemu-img info --output=json`. Used to
// size the target volume before vol-upload.
func sourceVirtualSize(path, format string) (uint64, error) {
	out, err := exec.Command("qemu-img", "info", "-f", format, "--output=json", path).Output()
	if err != nil {
		return 0, fmt.Errorf("qemu-img info: %w", err)
	}
	// Decode it properly: since qemu 8 the output also lists the image's
	// "children", ahead of the image's own fields, and the first
	// "virtual-size" in the text is then the length of the file.
	var info struct {
		VirtualSize uint64 `json:"virtual-size"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return 0, fmt.Errorf("parse qemu-img info: %w", err)
	}
	if info.VirtualSize == 0 {
		return 0, errors.New("virtual-size not in qemu-img info output")
	}
	return info.VirtualSize, nil
}
