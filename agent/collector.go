package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"kvm-center/internal/models"
)

// cpuSnapshot holds one /proc/stat reading for delta calculation.
type cpuSnapshot struct {
	total uint64
	idle  uint64
}

var prevCPU cpuSnapshot

// prevVMCPU must be guarded — several goroutines can call cpuPercent
// concurrently, such as the telemetry tick and the live-metrics gRPC
// streamer. A fresh "fatal error: concurrent
// map writes" from v5.31.0 prod confirmed the race. Mutex it.
var (
	prevVMCPUMu sync.Mutex
	prevVMCPU   = make(map[string]struct {
		cpuNs uint64
		ts    time.Time
	})
)

// lastVMs is the last complete answer of listVMs. It starts about ten commands
// for every VM, so what runs every few seconds uses domStats and this.
var lastVMs atomic.Pointer[[]models.VM]

// CollectTelemetry gathers host and VM metrics using /proc and virsh.
func CollectTelemetry(agentPort int) models.TelemetryPayload {
	p := models.TelemetryPayload{
		HostID:        hostname(),
		AgentPort:     agentPort,
		OS:            osRelease(),
		KernelVer:     kernelVersion(),
		LibvirtVer:    libvirtVersion(),
		CPUUsage:      cpuUsage(),
		CPUCount:      runtime.NumCPU(),
		MemUsage:      memUsage(),
		MemTotalMB:    memTotalMB(),
		MemFreeMB:     memFreeMB(),
		Uptime:        uptime(),
		AgentVersion:  Version,
		AgentRevision: models.AgentBuildRevision(GitSHA),
		Timestamp:     time.Now(),
		// v5.55.4 — ship the kvm-migrator pubkey on every tick so the
		// server can build the fleet-wide authorized_keys blob. The
		// cached value is loaded once at agent startup; empty here
		// means the file wasn't present and the server treats it as
		// "skip this host".
		MigratorPubkey: cachedMigratorPubkey,
		// v5.56.1 — same shape for /etc/ssh/ssh_host_*_key.pub so
		// the server can build the fleet-wide known_hosts blob.
		SSHHostKeys: cachedSSHHostKeys,
	}
	addMigrationTLS(&p)
	var err error
	if p.VMs, err = listVMs(); err == nil {
		p.Storage, err = listStoragePools()
	}
	if err != nil {
		// An empty list would say that this host has no VMs.
		log.Printf("telemetry: reporting without VMs and storage pools: %v", err)
		p.LibvirtError, p.VMs, p.Storage = err.Error(), nil, nil
		return p
	}
	collectHostHardware(&p)
	return p
}

// Limits for the questions to libvirt. When libvirtd or the monitor of a VM
// hangs, virsh waits for half a minute or for ever, and a host that does not
// report for two minutes counts as offline.
var (
	virshTimeout = 20 * time.Second
	vmTimeout    = 10 * time.Second // for all questions about one VM or pool
)

func virshRead(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "virsh", args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("libvirt did not answer \"virsh %s\" in time", args[0])
	case errors.As(err, &exit) && len(exit.Stderr) > 0:
		return nil, fmt.Errorf("virsh %s: %s", args[0], bytes.TrimSpace(exit.Stderr))
	}
	return out, err
}

// virshList runs one of the virsh commands that list names.
func virshList(command string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), virshTimeout)
	defer cancel()
	out, err := virshRead(ctx, command, "--all", "--name")
	return virshNames(string(out)), err
}

// domStats asks for the statistics of all VMs, or of one, with one command.
// The result has the values of each VM by its name.
func domStats(ctx context.Context, args ...string) (map[string]map[string]string, error) {
	out, err := virshRead(ctx, append([]string{"domstats"}, args...)...)
	if err != nil {
		return nil, err
	}
	return parseDomStats(string(out)), nil
}

func parseDomStats(out string) map[string]map[string]string {
	all := make(map[string]map[string]string)
	var vm map[string]string
	for _, line := range strings.Split(out, "\n") {
		if name, ok := strings.CutPrefix(line, "Domain: '"); ok {
			vm = make(map[string]string)
			all[strings.TrimSuffix(name, "'")] = vm
		} else if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && vm != nil {
			vm[key] = value
		}
	}
	return all
}

// ─── Host metrics ────────────────────────────────────────────────────────────

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return h
}

func kernelVersion() string {
	data, err := os.ReadFile("/proc/version")
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(data))
	if len(fields) >= 3 {
		return fields[2]
	}
	return ""
}

func osRelease() string {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"`)
		}
	}
	return runtime.GOOS
}

func libvirtVersion() string {
	out, err := exec.Command("virsh", "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func uptime() string {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return ""
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return ""
	}
	d := time.Duration(secs) * time.Second
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	}
	return fmt.Sprintf("%dh %dm", hours, mins)
}

// cpuUsage returns the host CPU usage percentage as a delta from the last call.
func cpuUsage() float64 {
	snap := readCPUStat()
	if prevCPU.total == 0 {
		prevCPU = snap
		return 0
	}
	usage := cpuUsageBetween(prevCPU, snap)
	prevCPU = snap
	return usage
}

func cpuUsageBetween(before, after cpuSnapshot) float64 {
	total, idle := float64(after.total)-float64(before.total), float64(after.idle)-float64(before.idle)
	if total <= 0 {
		return 0
	}
	// The kernel may count the wait for disks backwards.
	return math.Round(min(max(1-idle/total, 0), 1)*10000) / 100
}

func readCPUStat() cpuSnapshot {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuSnapshot{}
	}
	return parseCPUStat(string(data))
}

// parseCPUStat reads the line for all CPUs together:
// cpu user nice system idle iowait irq softirq steal guest guest_nice
func parseCPUStat(stat string) cpuSnapshot {
	for _, line := range strings.Split(stat, "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			break
		}
		var snap cpuSnapshot
		// The time of VMs, in the last two fields, is part of user and nice.
		for i, f := range fields[1:min(len(fields), 9)] {
			n, _ := strconv.ParseUint(f, 10, 64)
			snap.total += n
			if i == 3 || i == 4 { // a CPU that waits for a disk is idle too
				snap.idle += n
			}
		}
		return snap
	}
	return cpuSnapshot{}
}

func memTotalMB() uint64 {
	return parseMemField("MemTotal")
}

func memFreeMB() uint64 {
	return parseMemField("MemAvailable")
}

func memUsage() float64 {
	total := memTotalMB()
	free := memFreeMB()
	if total == 0 {
		return 0
	}
	used := total - free
	return math.Round((float64(used)/float64(total))*10000) / 100
}

func parseMemField(field string) uint64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, field+":") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, _ := strconv.ParseUint(fields[1], 10, 64)
				return kb / 1024 // convert kB → MB
			}
		}
	}
	return 0
}

// ─── VM metrics (via virsh) ──────────────────────────────────────────────────

// virshDomainXML holds fields from `virsh dumpxml` for VM hardware parsing.
type virshDomainXML struct {
	UUID string `xml:"uuid"`
	OS   struct {
		Type struct {
			Arch    string `xml:"arch,attr"`
			Machine string `xml:"machine,attr"`
			Value   string `xml:",chardata"`
		} `xml:"type"`
		Loader struct {
			Secure string `xml:"secure,attr"`
			Type   string `xml:"type,attr"`
			Path   string `xml:",chardata"`
		} `xml:"loader"`
		NVRAM struct {
			Format string `xml:"format,attr"`
			Path   string `xml:",chardata"`
		} `xml:"nvram"`
		Boot bootOrder `xml:"boot"`
	} `xml:"os"`
	CPU struct {
		Mode       string `xml:"mode,attr"`
		Migratable string `xml:"migratable,attr"`
	} `xml:"cpu"`
	Features struct {
		SMM *struct {
			State string `xml:"state,attr"`
		} `xml:"smm"`
	} `xml:"features"`
	Disks    []virshDisk    `xml:"devices>disk"`
	Ifaces   []virshIface   `xml:"devices>interface"`
	Hostdevs []virshHostdev `xml:"devices>hostdev"`
	TPMs     []struct {
		Model   string `xml:"model,attr"`
		Backend struct {
			Type    string `xml:"type,attr"`
			Version string `xml:"version,attr"`
		} `xml:"backend"`
	} `xml:"devices>tpm"`
	Videos []struct {
		Model struct {
			Type string `xml:"type,attr"`
		} `xml:"model"`
	} `xml:"devices>video"`
}

type bootOrder []struct {
	Dev string `xml:"dev,attr"`
}

// first is empty if the disks and network cards have an order instead.
func (b bootOrder) first() string {
	if len(b) == 0 {
		return ""
	}
	return b[0].Dev
}

type virshDisk struct {
	Type   string `xml:"type,attr"`
	Device string `xml:"device,attr"`
	Driver struct {
		Name string `xml:"name,attr"`
		Type string `xml:"type,attr"` // "qcow2", "raw"
	} `xml:"driver"`
	Source struct {
		File   string `xml:"file,attr"`
		Dev    string `xml:"dev,attr"`
		Pool   string `xml:"pool,attr"`
		Volume string `xml:"volume,attr"`
	} `xml:"source"`
	Target struct {
		Dev string `xml:"dev,attr"`
		Bus string `xml:"bus,attr"`
	} `xml:"target"`
}

type virshIface struct {
	Type string `xml:"type,attr"`
	MAC  struct {
		Address string `xml:"address,attr"`
	} `xml:"mac"`
	Source struct {
		Bridge  string `xml:"bridge,attr"`
		Network string `xml:"network,attr"`
	} `xml:"source"`
	Target struct {
		Dev string `xml:"dev,attr"`
	} `xml:"target"`
}

type virshHostdev struct {
	Mode   string `xml:"mode,attr"`
	Type   string `xml:"type,attr"`
	Source struct {
		Address struct {
			Domain   string `xml:"domain,attr"`
			Bus      string `xml:"bus,attr"`
			Slot     string `xml:"slot,attr"`
			Function string `xml:"function,attr"`
		} `xml:"address"`
	} `xml:"source"`
}

// Every question to a QEMU that hangs keeps a worker of libvirtd, for as long as
// QEMU hangs, also when virsh is gone. libvirtd has 20 by default. When none is
// left, no command for any VM of the host is answered.
const (
	vmsAtOnce  = 8 // VMs that are read at the same time
	maxHanging = 8 // when so many hang, no VM is asked what QEMU has to answer

	hangRetry = 5 * time.Minute
)

var (
	hangingBefore, hangingNow atomic.Int32 // VMs that hang, in the last report and in this one

	hangTimes   = map[string]time.Time{} // when a VM did not answer, by name
	hangTimesMu sync.Mutex
)

var occupiedTime = regexp.MustCompile(`^occupied \((\d+)\.`)

// answers tells whether libvirt can be asked about a VM what needs its QEMU or
// its disk files.
func answers(ctx context.Context, ref string, vm models.VM) bool {
	hangs := false
	if vm.State == models.VMStopped {
		hangTimesMu.Lock()
		hangs = time.Since(hangTimes[vm.Name]) < hangRetry
		hangTimesMu.Unlock()
	} else if out, err := virshRead(ctx, "domcontrol", ref); err == nil {
		// Says for how long libvirt has waited for QEMU, without asking it.
		if m := occupiedTime.FindSubmatch(out); m != nil {
			seconds, _ := strconv.Atoi(string(m[1]))
			hangs = seconds >= 5
		}
	}
	if hangs {
		hangingNow.Add(1)
	}
	return !hangs && max(hangingNow.Load(), hangingBefore.Load()) < maxHanging
}

// noteHanging is for a VM about which libvirt was asked, and did not answer.
func noteHanging(vm string) {
	hangingNow.Add(1)
	hangTimesMu.Lock()
	defer hangTimesMu.Unlock()
	maps.DeleteFunc(hangTimes, func(_ string, at time.Time) bool { return time.Since(at) > hangRetry })
	hangTimes[vm] = time.Now()
}

func listVMs() ([]models.VM, error) {
	names, err := virshList("list")
	if err != nil {
		return nil, err
	}

	// One storage that is gone can hang dozens of VMs, and each costs the whole
	// vmTimeout. One after the other they would make this host look offline.
	vms, failed := make([]models.VM, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	free := make(chan struct{}, vmsAtOnce)
	for i, name := range names {
		free <- struct{}{}
		wg.Go(func() {
			defer func() { <-free }()
			vms[i], failed[i] = buildVM(name)
		})
	}
	wg.Wait()
	hangingBefore.Store(hangingNow.Swap(0))

	if slices.ContainsFunc(failed, func(err error) bool { return err != nil }) {
		// The VM was deleted a moment ago, or libvirt went away.
		now, err := virshList("list")
		if err != nil {
			return nil, err
		}
		left := vms[:0]
		for i, vm := range vms {
			if failed[i] != nil {
				if !slices.Contains(now, vm.Name) {
					continue
				}
				vm = lastKnownVM(vm)
			}
			left = append(left, vm)
		}
		vms = left
	}
	seen := make(map[string]struct{})
	for _, vm := range vms {
		seen[vm.UUID] = struct{}{}
	}
	// Drop cpu.time baselines for deleted VMs. buildVM handles stops.
	sweepVMCPU(seen)
	lastVMs.Store(&vms)
	return vms, nil
}

// lastKnownVM is what the last report said about a VM that libvirt lists but
// says nothing or only its state about, for example because its process hangs in
// a storage that is gone. Without its UUID the server would take it for another VM.
func lastKnownVM(vm models.VM) models.VM {
	if last := lastReported(vm.Name); last.Name != "" && (vm.UUID == "" || strings.EqualFold(vm.UUID, last.UUID)) {
		last.State, last.CPUUsage, last.MemUsageMB = vm.State, 0, 0
		return last
	}
	return vm
}

// lastReported is the last report about a VM, or empty.
func lastReported(name string) models.VM {
	if last := lastVMs.Load(); last != nil {
		if i := slices.IndexFunc(*last, func(v models.VM) bool { return v.Name == name }); i >= 0 {
			return (*last)[i]
		}
	}
	return models.VM{}
}

// lastDiskSize is what the last report said about a disk of a VM.
func lastDiskSize(disks []models.VMDisk, path string) (capacityGB, allocationGB float64) {
	for _, d := range disks {
		if d.Path == path {
			return d.CapacityGB, d.AllocGB
		}
	}
	return 0, 0
}

// volumePath is the path of a disk that is defined as a volume of a pool. If
// libvirt does not answer, or the pool is stopped, the last report still knows it.
func volumePath(ctx context.Context, disks []models.VMDisk, d virshDisk) string {
	if out, err := virshRead(ctx, "vol-path", "--pool", d.Source.Pool, d.Source.Volume); err == nil {
		return strings.TrimSpace(string(out))
	}
	for _, last := range disks {
		// A target can be reassigned while the same VM is stopped.
		if last.Target == d.Target.Dev && d.Source.Pool != "" &&
			last.SourcePool == d.Source.Pool && last.SourceVolume == d.Source.Volume {
			return last.Path
		}
	}
	return ""
}

// virshNames reads the output of a virsh list command with --name. Names may
// contain spaces, so the tables that virsh prints without it are ambiguous.
func virshNames(out string) []string {
	return slices.DeleteFunc(strings.Split(out, "\n"), func(name string) bool {
		return strings.TrimSpace(name) == ""
	})
}

// buildVM fails only when nothing at all can be read about the VM.
func buildVM(name string) (models.VM, error) {
	ctx, cancel := context.WithTimeout(context.Background(), vmTimeout)
	defer cancel()
	vm := models.VM{
		Name:     name,
		State:    models.VMUnknown,
		Networks: []models.VMNetwork{},
	}

	ref, err := vmRef(ctx, name)
	if err != nil {
		return vm, err
	}

	// Get state, UUID, CPU count, memory, and autostart from dominfo.
	info := virshDomInfo(ctx, ref)
	if info != nil {
		vm.State = mapVMState(info["state"])
		vm.UUID = info["uuid"]
		vm.CPUCount, _ = strconv.Atoi(info["cpu(s)"])
		vm.MemTotalMB = parseKiBToMB(info["max memory"])
		vm.Autostart = strings.TrimSpace(info["autostart"]) == "enable"
	}
	// These two still answer when the process of the VM hangs.
	xmlData, xmlErr := virshRead(ctx, "dumpxml", ref)
	if xmlErr != nil {
		return vm, xmlErr
	}
	// Use the final inventory identity for all fallbacks. The name can
	// change hands between dominfo and dumpxml.
	var domXML virshDomainXML
	parsed := xml.Unmarshal(xmlData, &domXML) == nil
	if parsed && domXML.UUID != "" {
		vm.UUID = domXML.UUID
	}
	last := lastReported(name)
	if !commandUUIDPattern.MatchString(vm.UUID) || !strings.EqualFold(vm.UUID, last.UUID) {
		last = models.VM{}
	}
	vm.SnapshotCount = countSnapshots(ctx, ref)
	asked := answers(ctx, ref, vm)

	// Only report runtime memory usage for VMs that are actually
	// running — dominfo's "used memory" returns the persisted
	// allocation for stopped VMs, which would appear in the UI as
	// "using 100% of RAM" for every shut-off domain. dommemstat only
	// works on running VMs anyway, so gate the balloon usage read
	// on state=running. Stopped VMs report MemUsageMB = 0.
	if vm.State == models.VMRunning {
		usedMB, ok := uint64(0), false
		if asked {
			usedMB, ok = virshDomMemUsed(ctx, ref)
		}
		if ok {
			vm.MemUsageMB = usedMB
		} else if !asked || ctx.Err() != nil {
			vm.MemUsageMB = last.MemUsageMB
		} else {
			// Fallback for running VMs without virtio-balloon guest
			// driver: dommemstat isn't available, fall back to
			// the allocated value dominfo reports.
			vm.MemUsageMB = parseKiBToMB(info["used memory"])
		}
	}
	if vm.UUID == "" {
		vm.UUID = name // fallback
	}

	// Parse domain XML for hardware config, disks, network interfaces, PCI passthrough, etc.
	if parsed {
		// Machine type and CPU.
		vm.MachineType = domXML.OS.Type.Machine
		vm.CPUMode = domXML.CPU.Mode
		vm.BootDev = domXML.OS.Boot.first()

		// Firmware: BIOS, EFI, or EFI+SecureBoot.
		if domXML.OS.Loader.Path != "" {
			if domXML.OS.Loader.Secure == "yes" || (domXML.Features.SMM != nil && domXML.Features.SMM.State == "on") {
				vm.Firmware = "efi+secureboot"
			} else {
				vm.Firmware = "efi"
			}
		} else {
			vm.Firmware = "bios"
		}

		// Internal snapshot pre-flight: libvirt refuses
		// `virsh snapshot-create` on a pflash-firmware VM unless
		// the nvram is qcow2. The UI reads this reason to disable
		// the Take Snapshot button with a clear tooltip instead of
		// letting the operator hit a cryptic libvirt error.
		if domXML.OS.Loader.Type == "pflash" {
			fmtAttr := strings.ToLower(domXML.OS.NVRAM.Format)
			if fmtAttr != "qcow2" {
				vm.SnapshotsBlockedReason = "UEFI pflash nvram is raw format — libvirt requires qcow2 nvram for internal snapshots. Convert with `qemu-img convert -O qcow2 <nvram>.fd <nvram>.qcow2`, then edit the domain XML so the <nvram> element uses format=\"qcow2\" and points at the new file."
			}
		}

		// TPM.
		if len(domXML.TPMs) > 0 {
			vm.HasTPM = true
			vm.TPMVersion = domXML.TPMs[0].Backend.Version
		}

		// Video model.
		if len(domXML.Videos) > 0 {
			vm.VideoModel = domXML.Videos[0].Model.Type
		}

		// All disks (including cdrom).
		primarySet := false
		for _, d := range domXML.Disks {
			path := cmp.Or(d.Source.File, d.Source.Dev)
			if path == "" && d.Source.Volume != "" {
				path = volumePath(ctx, last.AllDisks, d)
			}
			vd := models.VMDisk{
				SourcePool:   d.Source.Pool,
				SourceVolume: d.Source.Volume,
				Target:       d.Target.Dev,
				Device:       d.Device,
				DiskType:     d.Driver.Type,
				Bus:          d.Target.Bus,
				Path:         path,
			}
			if d.Device == "disk" && path != "" {
				if asked {
					vd.CapacityGB, vd.AllocGB = domBlkInfoGB(ctx, ref, d)
				}
				if !asked || ctx.Err() != nil {
					vd.CapacityGB, vd.AllocGB = lastDiskSize(last.AllDisks, path)
				}
			}
			vm.AllDisks = append(vm.AllDisks, vd)
			// Primary disk for summary fields.
			if !primarySet && d.Device == "disk" && path != "" {
				vm.DiskPath = path
				vm.DiskType = d.Driver.Type
				vm.DiskTotalGB = vd.CapacityGB
				vm.DiskUsageGB = vd.AllocGB
				primarySet = true
			}
		}

		// PCI passthrough devices.
		for _, hd := range domXML.Hostdevs {
			if hd.Type != "pci" {
				continue
			}
			addr := fmt.Sprintf("%s:%s:%s.%s",
				strings.TrimPrefix(hd.Source.Address.Domain, "0x"),
				strings.TrimPrefix(hd.Source.Address.Bus, "0x"),
				strings.TrimPrefix(hd.Source.Address.Slot, "0x"),
				strings.TrimPrefix(hd.Source.Address.Function, "0x"))
			desc := lspciDesc(addr)
			vm.PCIDevices = append(vm.PCIDevices, models.VMPCIDevice{
				SourceAddr: addr,
				HostDesc:   desc,
			})
		}

		// Network interfaces.
		for _, iface := range domXML.Ifaces {
			net := models.VMNetwork{
				MAC:    iface.MAC.Address,
				Bridge: iface.Source.Bridge,
			}
			if net.Bridge == "" {
				net.Bridge = iface.Source.Network
			}
			if iface.Target.Dev != "" {
				net.Interface = iface.Target.Dev
				// Only read ifstats on running VMs. domifstat
				// against a stopped domain either errors or
				// returns the last-observed counters, which
				// then diff against the fresh baseline on the
				// next start and surface as phantom traffic.
				if vm.State == models.VMRunning {
					stats := virshIfStat(ctx, ref, iface.Target.Dev)
					net.RxBytes = stats[0]
					net.TxBytes = stats[1]
				}
			}
			vm.Networks = append(vm.Networks, net)
		}
	}

	// CPU usage via domstats delta. Running-only: a stopped domain
	// has cpu.time=0 (or the last-observed value depending on the
	// libvirt driver) which would either underflow or appear as
	// phantom load. forgetVMCPU drops any stale baseline so the
	// next start compares cleanly.
	if vm.State == models.VMRunning {
		vm.CPUUsage = vmCPUUsage(ctx, vm.UUID, name, vm.CPUCount)
	} else {
		forgetVMCPU(vm.UUID)
	}

	if asked && ctx.Err() != nil {
		noteHanging(name)
	}

	// Guest-agent info. Only attempt on running VMs — qemu-ga is unreachable otherwise.
	if asked && vm.State == models.VMRunning {
		collectGuestInfo(ctx, &vm, ref)
	}

	return vm, nil
}

// collectGuestInfo populates the guest-side fields of vm using qemu-guest-agent
// via virsh. Fields remain empty when qemu-ga is not installed or not responding.
func collectGuestInfo(ctx context.Context, vm *models.VM, name string) {
	info := virshGuestInfo(ctx, name)
	if len(info) == 0 {
		return
	}

	vm.GuestAgent = true
	vm.GuestSource = "qemu-ga"
	vm.GuestOS = firstNonEmpty(info["os.pretty-name"], info["os.name"])
	if vm.GuestOS != "" && info["os.version-id"] != "" && !strings.Contains(vm.GuestOS, info["os.version-id"]) {
		vm.GuestOS = vm.GuestOS + " " + info["os.version-id"]
	}
	vm.GuestHostname = info["hostname"]
	vm.GuestKernel = firstNonEmpty(info["os.kernel-release"], info["os.kernel-version"])

	// Filesystems: scan for fs.<N>.* keys.
	seenFS := make(map[string]*models.GuestFS)
	for k, v := range info {
		if !strings.HasPrefix(k, "fs.") {
			continue
		}
		rest := strings.TrimPrefix(k, "fs.")
		dot := strings.Index(rest, ".")
		if dot < 0 {
			continue
		}
		idx, prop := rest[:dot], rest[dot+1:]
		fs, ok := seenFS[idx]
		if !ok {
			fs = &models.GuestFS{}
			seenFS[idx] = fs
		}
		switch prop {
		case "mountpoint":
			fs.Mountpoint = v
		case "fstype":
			fs.FSType = v
		case "total-bytes":
			n, _ := strconv.ParseUint(v, 10, 64)
			fs.TotalGB = math.Round(float64(n)/(1024*1024*1024)*100) / 100
		case "used-bytes":
			n, _ := strconv.ParseUint(v, 10, 64)
			fs.UsedGB = math.Round(float64(n)/(1024*1024*1024)*100) / 100
		}
	}
	for _, fs := range seenFS {
		// Skip pseudo/virtual filesystems with no size info.
		if fs.TotalGB == 0 && fs.Mountpoint == "" {
			continue
		}
		vm.GuestFS = append(vm.GuestFS, *fs)
	}
	slices.SortFunc(vm.GuestFS, func(a, b models.GuestFS) int { return strings.Compare(a.Mountpoint, b.Mountpoint) })

	// Guest IPs via qemu-ga (not DHCP lease cache).
	vm.GuestIPs = virshDomIfAddrAgent(ctx, name)
}

// virshGuestInfo runs `virsh guestinfo <vm>` and returns parsed key/value pairs.
// Returns empty map if the guest agent is not responding.
func virshGuestInfo(ctx context.Context, name string) map[string]string {
	out, err := virshRead(ctx, "guestinfo", name)
	if err != nil {
		return map[string]string{}
	}
	m := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		idx := strings.Index(line, ":")
		if idx < 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if key != "" {
			m[key] = val
		}
	}
	return m
}

// virshDomIfAddrAgent returns non-loopback IPs reported by the qemu-guest-agent.
// Parses tolerantly: skips header/separator rows and continuation lines, and
// takes the last token of each line only when it looks like an IP/CIDR literal.
func virshDomIfAddrAgent(ctx context.Context, name string) []string {
	out, err := virshRead(ctx, "domifaddr", name, "--source", "agent")
	if err != nil {
		return nil
	}
	var ips []string
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		last := fields[len(fields)-1]
		// Must be CIDR-shaped; filters the header ("Address"), separator ("----"),
		// and "N/A" entries.
		slash := strings.Index(last, "/")
		if slash < 0 {
			continue
		}
		addr := last[:slash]
		// Reject anything that isn't a plausible v4 or v6 literal.
		if strings.Count(addr, ".") != 3 && !strings.Contains(addr, ":") {
			continue
		}
		if addr == "" || strings.HasPrefix(addr, "127.") || addr == "::1" || strings.HasPrefix(addr, "fe80:") {
			continue
		}
		ips = append(ips, addr)
	}
	return ips
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// countSnapshots returns the number of snapshots for the given VM.
// Returns 0 if the VM has no snapshots or the disk format doesn't support them.
func countSnapshots(ctx context.Context, name string) int {
	out, err := virshRead(ctx, "snapshot-list", "--name", "--", name)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func virshDomInfo(ctx context.Context, name string) map[string]string {
	out, err := virshRead(ctx, "dominfo", name)
	if err != nil {
		return nil
	}
	info := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		if idx := strings.Index(line, ":"); idx != -1 {
			key := strings.ToLower(strings.TrimSpace(line[:idx]))
			val := strings.TrimSpace(line[idx+1:])
			info[key] = val
		}
	}
	return info
}

// virshDomMemUsed returns actual guest-side memory usage in MB via dommemstat.
// Returns (0, false) when the balloon driver isn't reporting stats or
// its cache is stale.
//
// Before reading, we set --period 5 on the domain so the virtio-balloon
// driver refreshes its stats every 5 s. Without this, `dommemstat` can
// return cache values many DAYS old (a long-running VM was reading 137 MB on a
// 10 GB-used VM because the last_update was 6 days in the past).
// Setting period is idempotent and cheap; calling it every telemetry
// tick is fine.
func virshDomMemUsed(ctx context.Context, name string) (uint64, bool) {
	// Enable periodic balloon stat refresh. --live applies to the
	// running domain only; ignored if not supported (old libvirt,
	// non-virtio-balloon models). Errors here are non-fatal — we
	// still try to read whatever the current stats are.
	_, _ = virshRead(ctx, "dommemstat", name, "--period", "5", "--live")

	out, err := virshRead(ctx, "dommemstat", name)
	if err != nil {
		return 0, false
	}
	stats := make(map[string]uint64)
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 {
			stats[fields[0]], _ = strconv.ParseUint(fields[1], 10, 64)
		}
	}
	return balloonUsedMB(stats)
}

// balloonUsedMB calculates the memory in use from the values of dommemstat.
func balloonUsedMB(stats map[string]uint64) (uint64, bool) {
	// Reject obviously stale stats — the balloon driver can hold a
	// week-old reading if period was never set. 5 minutes is a
	// generous threshold; a healthy driver refreshes every 5 s.
	if at := stats["last_update"]; at > 0 && time.Since(time.Unix(int64(at), 0)) > 5*time.Minute {
		return 0, false
	}
	actual, hasActual := stats["actual"]
	available, hasAvail := stats["available"]
	unused, hasUnused := stats["unused"]
	diskCaches, hasDiskCaches := stats["disk_caches"]
	// Preferred formula: active (non-cache) usage — matches what
	// monitoring dashboards and `free -h | awk '{used-buff/cache}'`
	// show. The previous (available - unused) double-counted page
	// cache: a long-running VM with 18 GB of reclaimable cache reported 45%
	// usage when the real working set was ~20%.
	if hasActual && hasUnused && hasDiskCaches && actual >= unused+diskCaches {
		return (actual - unused - diskCaches) / 1024, true
	}
	// Fallback for guests whose balloon driver doesn't publish
	// disk_caches (older virtio-balloon, non-Linux guests, etc).
	// Keep the prior formula so we don't regress to zero.
	if hasAvail && hasUnused && available >= unused {
		return (available - unused) / 1024, true
	}
	return 0, false
}

// vmCPUUsage calculates CPU % by comparing domstats cpu.time readings.
// Callers must only invoke on running VMs — stopped domains leak a
// stale prevVMCPU entry that would underflow on the next start.
func vmCPUUsage(ctx context.Context, uuid, name string, cpuCount int) float64 {
	if !commandUUIDPattern.MatchString(uuid) {
		return 0
	}
	stats, err := domStats(ctx, "--cpu-total", "--nowait", uuid)
	if err != nil {
		return 0
	}
	return cpuPercent(uuid, stats[name]["cpu.time"], cpuCount)
}

// cpuPercent compares a cpu.time with the one before it.
func cpuPercent(uuid, cpuTime string, cpuCount int) float64 {
	cpuNs, err := strconv.ParseUint(cpuTime, 10, 64)
	if err != nil {
		return 0
	}
	now := time.Now()
	prevVMCPUMu.Lock()
	prev, hasPrev := prevVMCPU[uuid]
	// Counter went backwards — VM was restarted and cpu.time reset.
	// Drop the stale baseline; uint64 subtraction would wrap to a
	// huge positive number and render as a bogus percentage.
	if hasPrev && cpuNs < prev.cpuNs {
		hasPrev = false
	}
	prevVMCPU[uuid] = struct {
		cpuNs uint64
		ts    time.Time
	}{cpuNs, now}
	prevVMCPUMu.Unlock()

	if !hasPrev || cpuNs == 0 {
		return 0
	}

	elapsed := now.Sub(prev.ts).Seconds()
	if elapsed <= 0 || cpuCount <= 0 {
		return 0
	}
	deltaNs := float64(cpuNs - prev.cpuNs)
	pct := (deltaNs / (elapsed * float64(cpuCount) * 1e9)) * 100
	return math.Round(math.Min(pct, 100)*100) / 100
}

// forgetVMCPU drops the cached cpu.time baseline for a VM. Called
// when a VM transitions away from running so the next start doesn't
// compare against a stale counter.
func forgetVMCPU(uuid string) {
	prevVMCPUMu.Lock()
	delete(prevVMCPU, uuid)
	prevVMCPUMu.Unlock()
}

// sweepVMCPU evicts baselines for UUIDs no longer present in the
// running-VM set. Called from the telemetry tick so deleted
// domains clean up without a dedicated goroutine.
func sweepVMCPU(running map[string]struct{}) {
	prevVMCPUMu.Lock()
	for uuid := range prevVMCPU {
		if _, ok := running[uuid]; !ok {
			delete(prevVMCPU, uuid)
		}
	}
	prevVMCPUMu.Unlock()
}

func virshIfStat(ctx context.Context, vmName, iface string) [2]uint64 {
	out, err := virshRead(ctx, "domifstat", vmName, iface)
	if err != nil {
		return [2]uint64{}
	}
	var rx, tx uint64
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		switch fields[1] {
		case "rx_bytes":
			rx, _ = strconv.ParseUint(fields[2], 10, 64)
		case "tx_bytes":
			tx, _ = strconv.ParseUint(fields[2], 10, 64)
		}
	}
	return [2]uint64{rx, tx}
}

func mapVMState(s string) models.VMState {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "running":
		return models.VMRunning
	case "shut off", "shutoff":
		return models.VMStopped
	case "paused":
		return models.VMPaused
	case "crashed":
		return models.VMCrashed
	default:
		return models.VMUnknown
	}
}

func parseKiBToMB(s string) uint64 {
	// format: "8388608 KiB"
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0
	}
	n, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0
	}
	unit := ""
	if len(fields) > 1 {
		unit = strings.ToLower(fields[1])
	}
	switch unit {
	case "kib", "kb":
		return n / 1024
	case "mib", "mb":
		return n
	case "gib", "gb":
		return n * 1024
	default:
		return n / (1024 * 1024) // assume bytes
	}
}

// domBlkInfoGB runs `virsh domblkinfo <vm> <dev>` and returns the virtual
// disk capacity and actual host allocation in GB. This gives the real VM-level
// values instead of the hypervisor's storage pool stats.
// For a VM that is off, libvirt cannot do this with a volume of a pool.
func domBlkInfoGB(ctx context.Context, vmName string, d virshDisk) (capacityGB, allocationGB float64) {
	out, err := virshRead(ctx, "domblkinfo", vmName, d.Target.Dev)
	if err != nil && d.Source.Volume != "" {
		out, err = virshRead(ctx, "vol-info", "--bytes", "--pool", d.Source.Pool, d.Source.Volume)
	}
	if err != nil {
		return 0, 0
	}
	gb := 1024.0 * 1024.0 * 1024.0
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		val, _ := strconv.ParseUint(fields[1], 10, 64)
		switch fields[0] {
		case "Capacity:":
			capacityGB = math.Round(float64(val)/gb*100) / 100
		case "Allocation:":
			allocationGB = math.Round(float64(val)/gb*100) / 100
		}
	}
	return
}

// lspciDesc returns the lspci description line for a PCI address like "0000:05:00.0".
func lspciDesc(addr string) string {
	// Without its domain, the address stands for a device in every domain.
	out, err := exec.Command("lspci", "-D", "-s", addr).Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	// Strip the address prefix to return just the description.
	if idx := strings.Index(line, " "); idx > 0 {
		return strings.TrimSpace(line[idx+1:])
	}
	return line
}

// ─── Host hardware collection ────────────────────────────────────────────────

// collectHostHardware populates the hardware fields on a TelemetryPayload
// from virsh nodeinfo, lspci, and /sys/kernel/iommu_groups/.
func collectHostHardware(p *models.TelemetryPayload) {
	info := virshNodeInfo()
	p.CPUModel = info["cpu model"]
	p.Sockets, _ = strconv.Atoi(info["cpu socket(s)"])
	p.CoresPerSocket, _ = strconv.Atoi(info["core(s) per socket"])
	p.ThreadsPerCore, _ = strconv.Atoi(info["thread(s) per core"])
	p.NUMANodes, _ = strconv.Atoi(info["numa cell(s)"])
	p.PCIDevices = collectPCIDevices()
	p.GPUs = collectGPUs()
}

func virshNodeInfo() map[string]string {
	ctx, cancel := context.WithTimeout(context.Background(), virshTimeout)
	defer cancel()
	out, err := virshRead(ctx, "nodeinfo")
	if err != nil {
		return nil
	}
	info := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		if idx := strings.Index(line, ":"); idx > 0 {
			key := strings.ToLower(strings.TrimSpace(line[:idx]))
			val := strings.TrimSpace(line[idx+1:])
			info[key] = val
		}
	}
	return info
}

var (
	lspciFailure   string
	lspciFailureMu sync.Mutex
)

// listPCI runs lspci. It is asked with every report, so a failure is logged only
// when it is a new one.
func listPCI(args ...string) ([]byte, error) {
	out, err := exec.Command("lspci", args...).Output()
	failure := ""
	if err != nil {
		failure = err.Error()
	}
	lspciFailureMu.Lock()
	defer lspciFailureMu.Unlock()
	if failure != "" && failure != lspciFailure {
		log.Printf("lspci failed, so this host reports no PCI devices and GPUs (is pciutils installed?): %v", err)
	}
	lspciFailure = failure
	return out, err
}

func collectGPUs() []string {
	out, err := listPCI()
	if err != nil {
		return []string{}
	}
	gpus := []string{}
	for _, line := range strings.Split(string(out), "\n") {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "vga") || strings.Contains(lower, "3d controller") || strings.Contains(lower, "display") {
			gpus = append(gpus, strings.TrimSpace(line))
		}
	}
	return gpus
}

// shortPCI leaves the PCI domain out of an address when it is 0000, the only
// one that most hosts have.
func shortPCI(addr string) string { return strings.TrimPrefix(addr, "0000:") }

func collectPCIDevices() []models.HostPCIDevice {
	// lspci names the domain only on hosts with several, unless it is told to.
	out, err := listPCI("-D", "-nn")
	if err != nil {
		return []models.HostPCIDevice{}
	}
	iommuMap := loadIOMMUGroups()
	devs := []models.HostPCIDevice{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		addr := ""
		desc := line
		if idx := strings.Index(line, " "); idx > 0 {
			addr = shortPCI(line[:idx])
			desc = strings.TrimSpace(line[idx+1:])
		}
		dtype := ""
		if cidx := strings.Index(desc, ":"); cidx > 0 {
			dtype = strings.TrimSpace(desc[:cidx])
		}
		group := -1
		if g, ok := iommuMap[addr]; ok {
			group = g
		}
		devs = append(devs, models.HostPCIDevice{
			Address:     addr,
			Type:        dtype,
			Description: desc,
			IOMMUGroup:  group,
		})
	}
	return devs
}

var iommuGroupsDir = "/sys/kernel/iommu_groups" // another one in tests

// loadIOMMUGroups returns the IOMMU group of each device by its shortPCI address.
func loadIOMMUGroups() map[string]int {
	m := make(map[string]int)
	groups, err := os.ReadDir(iommuGroupsDir)
	if err != nil {
		return m
	}
	for _, g := range groups {
		gid, err := strconv.Atoi(g.Name())
		if err != nil {
			continue
		}
		devDir := filepath.Join(iommuGroupsDir, g.Name(), "devices")
		devs, err := os.ReadDir(devDir)
		if err != nil {
			continue
		}
		for _, d := range devs {
			m[shortPCI(d.Name())] = gid
		}
	}
	return m
}

// ─── Storage pools ───────────────────────────────────────────────────────────

func listStoragePools() ([]models.StoragePool, error) {
	names, err := virshList("pool-list")
	if err != nil {
		return nil, err
	}

	pools := []models.StoragePool{}
	for _, name := range names {
		pools = append(pools, virshPoolInfo(name))
	}
	return pools, nil
}

func virshPoolInfo(name string) models.StoragePool {
	ctx, cancel := context.WithTimeout(context.Background(), vmTimeout)
	defer cancel()
	pool := models.StoragePool{Name: name}

	out, err := virshRead(ctx, "pool-info", name)
	if err != nil {
		return pool
	}
	info := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		if idx := strings.Index(line, ":"); idx != -1 {
			key := strings.ToLower(strings.TrimSpace(line[:idx]))
			val := strings.TrimSpace(line[idx+1:])
			info[key] = val
		}
	}
	pool.CapacityGB = parsePoolSize(info["capacity"])
	pool.AllocationGB = parsePoolSize(info["allocation"])
	pool.AvailableGB = parsePoolSize(info["available"])
	pool.State = info["state"]

	// Get the pool type and path from pool-dumpxml.
	xmlOut, err := virshRead(ctx, "pool-dumpxml", name)
	if err == nil {
		var poolXML struct {
			Type   string `xml:"type,attr"`
			Target struct {
				Path string `xml:"path"`
			} `xml:"target"`
		}
		if err := xml.Unmarshal(xmlOut, &poolXML); err == nil {
			pool.PoolType, pool.Path = poolXML.Type, poolXML.Target.Path
		}
	}

	// libvirt keeps the figures from the last time it refreshed the pool.
	// Growing disks and deleted files are not in them.
	if pool.State == "running" && slices.Contains([]string{"dir", "fs", "netfs"}, pool.PoolType) {
		if size, free, ok := fileSystemSpace(pool.Path); ok {
			pool.CapacityGB, pool.AllocationGB, pool.AvailableGB = toGB(size), toGB(size-free), toGB(free)
		}
	}
	return pool
}

func toGB(bytes uint64) float64 { return math.Round(float64(bytes)/(1<<30)*100) / 100 }

var stuckFileSystems sync.Map // paths that did not answer yet

// fileSystemSpace counts like libvirt does for a pool that is a directory. The
// answer never comes when an NFS server is gone.
func fileSystemSpace(path string) (size, free uint64, ok bool) {
	if _, stuck := stuckFileSystems.Load(path); stuck {
		return 0, 0, false
	}
	done := make(chan error, 1)
	var st syscall.Statfs_t
	go func() { done <- statfs(path, &st) }()
	select {
	case err := <-done:
		if err != nil || st.Bfree > st.Blocks {
			return 0, 0, false
		}
		unit := uint64(cmp.Or(st.Frsize, st.Bsize))
		return st.Blocks * unit, st.Bfree * unit, true
	case <-time.After(statfsTimeout):
		stuckFileSystems.Store(path, true)
		go func() { <-done; stuckFileSystems.Delete(path) }()
		return 0, 0, false
	}
}

var (
	statfs        = syscall.Statfs
	statfsTimeout = 2 * time.Second
)

// poolUnits has the units of virsh pool-info, as powers of 1024 from GiB.
var poolUnits = map[string]float64{"B": -3, "KIB": -2, "MIB": -1, "GIB": 0, "TIB": 1, "PIB": 2, "EIB": 3}

// parsePoolSize turns virsh sizes like "908.00 KiB" or "1.00 TiB" into GiB.
func parsePoolSize(s string) float64 {
	number, unit, _ := strings.Cut(strings.TrimSpace(s), " ")
	n, err := strconv.ParseFloat(number, 64)
	power, known := poolUnits[strings.ToUpper(strings.TrimSpace(unit))]
	if err != nil || !known {
		return 0
	}
	return math.Round(n*math.Pow(1024, power)*100) / 100
}
