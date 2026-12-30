package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// vmNameRe is the accept pattern for operator-supplied VM names. It is
// the conservative intersection of "valid libvirt domain name" and
// "safe as a bare argv/shell token": letters, digits, and the
// punctuation libvirt domains commonly use (_ . + -), 1..64 chars. No
// whitespace, no shell metacharacters, no path separators.
var vmNameRe = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,64}$`)

// validVMName rejects any VM name that could inject arguments or shell
// commands. Every operator-supplied name is passed to
// exec.Command("virsh", …) and, on the SSH migrate path, interpolated
// into remote shell strings, so a name with metacharacters or a
// leading '-' (parsed as a flag) is an injection vector. Accepted names
// match vmNameRe, do not start with '-' and are not a number. Returns a descriptive error
// naming the offending value otherwise; callers surface it to the
// operator.
func validVMName(name string) error {
	if name == "" {
		return fmt.Errorf("VM name is required")
	}
	if len(name) > 64 {
		return fmt.Errorf("VM name %q too long (max 64 characters)", name)
	}
	if strings.HasPrefix(name, "-") {
		return fmt.Errorf("VM name %q must not start with '-'", name)
	}
	if numericName.MatchString(name) {
		return fmt.Errorf("VM name %q must not be a number: libvirt would take it for the ID of a running VM", name)
	}
	if !vmNameRe.MatchString(name) {
		return fmt.Errorf("VM name %q contains invalid characters (allowed: letters, digits, and _ . + -)", name)
	}
	return nil
}

// VMCreateRequest is the JSON body for POST /vm-create.
type VMCreateRequest struct {
	Name       string `json:"name"`
	Memory     int    `json:"memory_mb"`
	VCPUs      int    `json:"vcpus"`
	DiskSizeGB int    `json:"disk_size_gb"`
	DiskFormat string `json:"disk_format"` // "qcow2" or "raw"
	OSVariant  string `json:"os_variant"`  // e.g. "rocky9", "ubuntu24.04"
	ISOPath    string `json:"iso_path"`    // path to install media (empty for import)
	ImportDisk string `json:"import_disk"` // path to existing disk image (empty for new)
	Bridge     string `json:"bridge"`      // e.g. "br0"
	PoolPath   string `json:"pool_path"`   // e.g. "/var/lib/libvirt/images"
	Firmware   string `json:"firmware"`    // "bios" or "efi"
	Autostart  bool   `json:"autostart"`
}

// handleVMCreateInfo returns host capabilities for the create-VM form.
// GET /vm-create-info
func handleVMCreateInfo(w http.ResponseWriter, r *http.Request) {
	info := map[string]any{}

	// OS variants. Initialise as empty slice — see vmcreate.go's
	// bridges/pools/isos sections for the same pattern + rationale:
	// Go nil slices serialise to JSON `null`, which crashes the SPA's
	// `.length` accessor. v5.60.13 — same fix class as v5.60.12's
	// filebrowser fix; applied here pre-emptively to every list this
	// handler returns.
	variants := []string{}
	out, err := exec.Command("virt-install", "--osinfo", "list").Output()
	if err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			v, _, _ := strings.Cut(line, ",") // aliases follow the comma
			if v = strings.TrimSpace(v); v != "" {
				variants = append(variants, v)
			}
		}
	}
	info["os_variants"] = variants

	// Networks (bridges). v5.55.5: always scan BOTH libvirt-managed
	// networks AND OS-level bridges, deduped. Pre-v5.55.5 we only
	// fell through to the OS scan when libvirt had zero networks —
	// so a host with libvirt's `default` (wrapping `virbr0`) plus an
	// OS `br0` bridged to the physical NIC reported only `virbr0`,
	// hiding the LAN-routable bridge from the operator's VM-create
	// wizard. Operators deploying kvmc into existing hypervisor
	// estates frequently have OS-level bridges that aren't wrapped
	// by libvirt networks; both should be selectable.
	bridgeSet := make(map[string]struct{})
	out, _ = exec.Command("virsh", "net-list", "--name").Output()
	for _, line := range strings.Split(string(out), "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		xmlOut, err := exec.Command("virsh", "net-dumpxml", name).Output()
		if err == nil && strings.Contains(string(xmlOut), "bridge name=") {
			start := strings.Index(string(xmlOut), "bridge name='")
			if start >= 0 {
				rest := string(xmlOut)[start+len("bridge name='"):]
				end := strings.Index(rest, "'")
				if end > 0 {
					bridgeSet[rest[:end]] = struct{}{}
				}
			}
		}
	}
	out, _ = exec.Command("ip", "link", "show", "type", "bridge").Output()
	connected, empty := parseBridges(string(out))
	for _, name := range connected {
		bridgeSet[name] = struct{}{}
	}
	bridges := make([]string, 0, len(bridgeSet)+len(empty))
	for b := range bridgeSet {
		bridges = append(bridges, b)
	}
	sort.Strings(bridges)
	// The form selects the first one, so those nobody uses yet come last.
	for _, name := range empty {
		if _, ok := bridgeSet[name]; !ok {
			bridges = append(bridges, name)
		}
	}
	info["bridges"] = bridges

	// Storage pools.
	type poolInfo struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	pools := []poolInfo{}
	out, _ = exec.Command("virsh", "pool-list", "--name").Output()
	for _, line := range strings.Split(string(out), "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		xmlOut, _ := exec.Command("virsh", "pool-dumpxml", name).Output()
		pools = append(pools, poolInfo{Name: name, Path: extractPoolPath(string(xmlOut))})
	}
	info["pools"] = pools

	// ISOs in pools.
	isos := []string{}
	for _, p := range pools {
		entries, _ := os.ReadDir(p.Path) // fails for pools that are not directories
		for _, e := range entries {
			if strings.EqualFold(filepath.Ext(e.Name()), ".iso") && !strings.HasPrefix(e.Name(), ".") {
				isos = append(isos, filepath.Join(p.Path, e.Name()))
			}
		}
	}
	info["isos"] = isos

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(info)
}

// checkValues runs after the defaults are filled in.
func (req VMCreateRequest) checkValues(roots []string) error {
	if err := checkPlainName("bridge", req.Bridge); err != nil {
		return err
	}
	if req.OSVariant != "" {
		if err := checkPlainName("OS variant", req.OSVariant); err != nil {
			return err
		}
	}
	if req.ImportDisk != "" {
		return checkPoolImage(req.ImportDisk, roots)
	}
	if req.DiskFormat != "qcow2" && req.DiskFormat != "raw" {
		return fmt.Errorf("invalid disk format %q", req.DiskFormat)
	}
	if req.ISOPath != "" {
		if err := checkPoolFile(req.ISOPath, roots); err != nil {
			return err
		}
	}
	return checkPoolDir(req.PoolPath, roots)
}

// volumesAreDevices tells whether the pool at path makes block devices instead
// of files. virt-install refuses a format for those, even raw.
func volumesAreDevices(path string) bool {
	pools, _ := listStoragePools()
	for _, p := range pools {
		if filepath.Clean(p.Path) == filepath.Clean(path) {
			return p.PoolType == "logical" || p.PoolType == "zfs"
		}
	}
	return false
}

// handleVMCreate creates a new VM via virt-install.
// POST /vm-create
func handleVMCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}

	var req VMCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}

	if err := validVMName(req.Name); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	if req.Memory == 0 || req.VCPUs == 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "name, memory_mb, and vcpus are required"})
		return
	}

	if req.DiskFormat == "" {
		req.DiskFormat = "qcow2"
	}
	if req.Bridge == "" {
		req.Bridge = "br0"
	}
	if req.PoolPath == "" {
		req.PoolPath = "/var/lib/libvirt/images"
	}
	if req.Firmware == "" {
		req.Firmware = "bios"
	}

	// virt-install --osinfo list prints aliases as "debian11, debianbullseye".
	req.OSVariant, _, _ = strings.Cut(req.OSVariant, ",")
	if err := req.checkValues(storageBrowseAllowedRoots()); err != nil {
		storageError(w, http.StatusBadRequest, err.Error())
		return
	}

	// virt-install uses an existing file as it is. Deleting a VM keeps its disk,
	// so an earlier VM of this name may have left one.
	diskPath, diskOptions := filepath.Join(req.PoolPath, req.Name+"."+req.DiskFormat), ",format="+req.DiskFormat
	if volumesAreDevices(req.PoolPath) {
		diskPath, diskOptions = filepath.Join(req.PoolPath, req.Name), ""
	}
	if req.ImportDisk == "" {
		if _, err := os.Lstat(diskPath); err == nil {
			storageError(w, http.StatusConflict, "the disk file "+diskPath+" already exists, perhaps from a deleted VM; choose another VM name, or import that disk to use it")
			return
		} else if !errors.Is(err, fs.ErrNotExist) {
			storageError(w, http.StatusInternalServerError, "cannot check for an existing disk: "+err.Error())
			return
		}
	}

	args := []string{
		"--name", req.Name,
		"--memory", strconv.Itoa(req.Memory),
		"--vcpus", strconv.Itoa(req.VCPUs),
		"--network", "bridge=" + req.Bridge + ",model=virtio",
		"--graphics", "vnc,listen=127.0.0.1",
		"--noautoconsole",
		"--channel", "unix,target.type=virtio,target.name=org.qemu.guest_agent.0",
		"--memballoon", "virtio",
		"--rng", "/dev/urandom",
	}

	// OS variant.
	if req.OSVariant != "" {
		args = append(args, "--os-variant", req.OSVariant)
	}

	// Firmware.
	if req.Firmware == "efi" {
		args = append(args, "--boot", "uefi")
	}

	// Disk.
	if req.ImportDisk != "" {
		// Import existing disk image.
		args = append(args, "--disk", req.ImportDisk+",bus=virtio", "--import")
	} else {
		diskSpec := fmt.Sprintf("path=%s,size=%d%s,bus=virtio", diskPath, req.DiskSizeGB, diskOptions)
		args = append(args, "--disk", diskSpec)
	}

	// Install media.
	if req.ISOPath != "" && req.ImportDisk == "" {
		args = append(args, "--cdrom", req.ISOPath)
	} else if req.ImportDisk == "" {
		// No ISO and no import — PXE boot.
		args = append(args, "--pxe")
	}

	log.Printf("vm-create: virt-install %s", strings.Join(args, " "))

	cmd := exec.Command("virt-install", args...)
	// Without an OS variant it looks for one on the install medium. From version
	// 4 on it refuses when it finds none, unless told to go on with generic settings.
	cmd.Env = append(os.Environ(), "VIRTINSTALL_OSINFO_DISABLE_REQUIRE=1")
	out, err := cmd.CombinedOutput()
	output := strings.TrimSpace(string(out))

	if err != nil {
		log.Printf("vm-create failed: %v — %s", err, output)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]any{
			"success": false,
			"error":   cmp.Or(virtInstallError(output), err.Error()),
		})
		return
	}

	answer := map[string]any{
		"success": true,
		"message": fmt.Sprintf("VM '%s' created successfully", req.Name),
		"output":  output,
	}
	if req.Autostart {
		if out, err := exec.Command("virsh", "autostart", req.Name).CombinedOutput(); err != nil {
			answer["warning"] = "it will not start with the host: " + cmp.Or(strings.TrimSpace(string(out)), err.Error())
			log.Printf("vm-create: autostart of %s failed: %v: %s", req.Name, err, out)
		}
	}

	log.Printf("vm-create ok: %s", req.Name)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(answer)
}

// virtInstallError returns the reason in the output of a failed virt-install. Before
// it come warnings and progress, after it general advice.
func virtInstallError(output string) string {
	_, reason, _ := strings.Cut("\n"+output, "\nERROR ")
	reason, _, _ = strings.Cut(reason, "\nDomain installation does not appear to have been successful")
	return cmp.Or(strings.TrimSpace(reason), output)
}

// parseBridges reads the output of "ip link show type bridge". It returns the
// bridges that are switched on, those without a connected port separately.
func parseBridges(out string) (connected, empty []string) {
	for _, line := range strings.Split(out, "\n") {
		// 3: br0: <NO-CARRIER,BROADCAST,MULTICAST,UP> mtu 1500 … state DOWN …
		fields := strings.Fields(line)
		if len(fields) < 3 || !strings.HasPrefix(fields[2], "<") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimSuffix(fields[1], ":"), "@")
		flags := strings.Split(strings.Trim(fields[2], "<>"), ",")
		switch {
		case strings.Contains(line, "state UP"):
			connected = append(connected, name)
		case slices.Contains(flags, "UP"):
			empty = append(empty, name)
		}
	}
	sort.Strings(empty)
	return connected, empty
}
