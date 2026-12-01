package baseline

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// sysDiskSectorBytes is the fixed unit sysfs uses for /sys/block/*/size. It is
// always 512 bytes, independent of the device's logical or physical sector size.
const sysDiskSectorBytes = 512

// sysContainerMarkers are substrings that identify a container runtime in
// cgroup and mount paths. cgroup v1 names the runtime, cgroup v2 usually does
// not, which is why the mount table is checked as well.
var sysContainerMarkers = []string{"docker", "kubepods", "containerd", "libpod", "podman", "lxc", "crio"}

// collectSystem fills Host, CPU, Memory, PCI, Net and Disk from procfs/sysfs.
//
// Each section degrades independently: missing files or directories are
// recorded in b.Unavailable with the path that was tried and never replaced by
// a plausible-looking zero. Only an unusable proc root (the one input every
// section needs) aborts collection.
func collectSystem(ctx context.Context, opts *Options, b *Baseline) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if opts == nil {
		return fmt.Errorf("baseline: collectSystem called with nil options")
	}
	// Work on a copy so a caller that skipped normalize still gets the same
	// defaults Collect applies, without mutating the caller's Options.
	local := *opts
	if local.ProcRoot == "" {
		local.ProcRoot = "/proc"
	}
	if local.SysRoot == "" {
		local.SysRoot = "/sys"
	}
	if local.Now == nil {
		local.Now = time.Now
	}
	if info, err := os.Stat(local.ProcRoot); err != nil {
		return fmt.Errorf("baseline: proc root %q is not usable: %w", local.ProcRoot, err)
	} else if !info.IsDir() {
		return fmt.Errorf("baseline: proc root %q is not a directory", local.ProcRoot)
	}

	collectSystemHost(&local, b)
	collectSystemCPU(&local, b)
	collectSystemMemory(ctx, &local, b)
	collectSystemPCI(&local, b)
	collectSystemNet(&local, b)
	collectSystemDisk(&local, b)
	return nil
}

// collectSystemHost reads the host identity from procfs, os-release and the
// container markers.
func collectSystemHost(opts *Options, b *Baseline) {
	host := &b.Host
	host.Arch = runtime.GOARCH
	host.Source = "procfs/sysfs"

	hostnamePath := filepath.Join(opts.ProcRoot, "sys", "kernel", "hostname")
	if name, ok := sysReadTrimmed(hostnamePath); ok && name != "" {
		host.Hostname = name
	} else {
		b.unavailable("host", "hostname", fmt.Sprintf("%s is missing or empty", hostnamePath))
	}

	osReleasePath := sysRootedPath(opts.RootPrefix, "etc/os-release")
	name, version, err := sysParseOSRelease(osReleasePath)
	if err != nil {
		b.unavailable("host", "os_release", fmt.Sprintf("%s is not readable: %v", osReleasePath, err))
	} else {
		if name != "" {
			host.OSName = name
		} else {
			b.unavailable("host", "os_name", fmt.Sprintf("%s has no NAME field", osReleasePath))
		}
		if version != "" {
			host.OSVersion = version
		} else {
			b.unavailable("host", "os_version", fmt.Sprintf("%s has neither VERSION nor VERSION_ID", osReleasePath))
		}
	}

	if kernel := sysKernelRelease(opts.ProcRoot); kernel != "" {
		host.Kernel = kernel
	} else {
		b.unavailable("host", "kernel", fmt.Sprintf("neither %s nor %s is readable",
			filepath.Join(opts.ProcRoot, "version"),
			filepath.Join(opts.ProcRoot, "sys", "kernel", "osrelease")))
	}

	uptimePath := filepath.Join(opts.ProcRoot, "uptime")
	if uptime, ok := sysReadUptime(uptimePath); ok {
		host.UptimeSeconds = uptime
		// Deriving the boot time from uptime and the current wall clock is only
		// safe while the uptime still fits in int64 seconds; beyond that the
		// subtraction would wrap and produce a nonsensical timestamp.
		if uptime <= 1<<62 {
			boot := time.Unix(opts.Now().Unix()-int64(uptime), 0)
			host.BootTime = boot.UTC().Format(time.RFC3339)
		}
	} else {
		b.unavailable("host", "uptime", fmt.Sprintf("%s is missing or has no numeric first field", uptimePath))
	}

	// DMI identity. On arm64 servers /proc/cpuinfo has no model name, so this is
	// the only place the machine model appears. Missing files are normal (many
	// VMs and containers hide the DMI tree), so this is silent when absent.
	for _, f := range []struct {
		field string
		dst   *string
	}{
		{"sys_vendor", &host.SystemVendor},
		{"product_name", &host.SystemModel},
		{"board_name", &host.BoardName},
		{"bios_version", &host.BIOSVersion},
	} {
		p := sysRootedPath(opts.RootPrefix, "sys/class/dmi/id/"+f.field)
		if v, ok := sysReadTrimmed(p); ok && v != "" {
			*f.dst = v
		}
	}
}

// collectSystemCPU reads /proc/cpuinfo and the cpu0 cpufreq/cache attributes,
// plus the NUMA node layout.
func collectSystemCPU(opts *Options, b *Baseline) {
	cpu := &b.CPU
	cpu.Source = "procfs/sysfs"

	infoPath := filepath.Join(opts.ProcRoot, "cpuinfo")
	data, err := os.ReadFile(infoPath)
	if err != nil {
		b.unavailable("cpu", "", fmt.Sprintf("%s is not readable: %v", infoPath, err))
		return
	}
	blocks := sysParseCPUBlocks(data)
	if len(blocks) == 0 {
		b.unavailable("cpu", "", fmt.Sprintf("%s contains no processor records", infoPath))
		return
	}

	for _, block := range blocks {
		if cpu.Model == "" {
			cpu.Model = sysFirstValue(block, "model name", "Processor", "Hardware")
		}
		if cpu.Vendor == "" {
			cpu.Vendor = sysFirstValue(block, "vendor_id", "CPU implementer", "vendor")
		}
	}
	if cpu.Model == "" {
		// arm64 cpuinfo has no "model name"; derive a factual identity from the
		// implementer/part pair instead of leaving the field blank or guessing a
		// marketing name.
		if ident := sysCPUIdentity(blocks); ident != "" {
			cpu.Model = ident
		}
	}
	if cpu.Model == "" {
		b.unavailable("cpu", "model", fmt.Sprintf("%s has no model name field and no CPU implementer/part", infoPath))
	}
	if cpu.Vendor == "" {
		b.unavailable("cpu", "vendor", fmt.Sprintf("%s has no vendor_id field", infoPath))
	}

	threads := 0
	for _, block := range blocks {
		if _, ok := block["processor"]; ok {
			threads++
		}
	}
	if threads == 0 {
		threads = len(blocks)
	}
	cpu.Threads = threads

	sockets := map[string]struct{}{}
	cores := map[string]struct{}{}
	sawPhysicalID := false
	sawCoreID := false
	for _, block := range blocks {
		physicalID, hasPhysical := block["physical id"]
		if !hasPhysical {
			continue
		}
		sawPhysicalID = true
		sockets[physicalID] = struct{}{}
		coreID, hasCore := block["core id"]
		if hasCore {
			sawCoreID = true
			cores[physicalID+"/"+coreID] = struct{}{}
		}
	}
	// arm64 cpuinfo usually lacks physical id / core id entirely; sysfs topology
	// is authoritative there and works on x86 too, so prefer it when available.
	if topoSockets, topoCores, ok := sysTopologyCounts(opts); ok {
		cpu.Sockets, cpu.Cores = topoSockets, topoCores
	} else {
		if sawPhysicalID {
			cpu.Sockets = len(sockets)
		} else {
			b.unavailable("cpu", "sockets", fmt.Sprintf("%s has no physical id field and sysfs topology is unreadable", infoPath))
		}
		if sawCoreID {
			cpu.Cores = len(cores)
		} else {
			b.unavailable("cpu", "cores", fmt.Sprintf("%s has no core id field and sysfs topology is unreadable", infoPath))
		}
	}

	collectSystemCPUFreq(opts, b)
	collectSystemCPUCache(opts, b)
	collectSystemNUMANodes(opts, b)
}

// collectSystemCPUFreq reads cpu0's cpufreq attributes. cpu0 is used as the
// representative CPU because every policy on a homogeneous host reports the
// same values, and big.LITTLE hybrids would need a per-policy layout the
// schema does not have.
func collectSystemCPUFreq(opts *Options, b *Baseline) {
	freqDir := filepath.Join(opts.SysRoot, "devices", "system", "cpu", "cpu0", "cpufreq")
	if info, err := os.Stat(freqDir); err != nil || !info.IsDir() {
		b.unavailable("cpu", "freq", fmt.Sprintf("%s is missing; CPU frequency is unknown", freqDir))
		return
	}
	fields := []struct {
		name string
		file string
		dst  *int
	}{
		{"max_freq", "cpuinfo_max_freq", &b.CPU.MaxFreqMHz},
		{"min_freq", "cpuinfo_min_freq", &b.CPU.MinFreqMHz},
		{"cur_freq", "scaling_cur_freq", &b.CPU.CurFreqMHz},
	}
	for _, field := range fields {
		path := filepath.Join(freqDir, field.file)
		if mhz, ok := sysReadFreqMHz(path); ok {
			*field.dst = mhz
		} else {
			b.unavailable("cpu", field.name, fmt.Sprintf("%s is missing or not a frequency in kHz", path))
		}
	}
}

// collectSystemCPUCache reads the cache hierarchy below cpu0.
func collectSystemCPUCache(opts *Options, b *Baseline) {
	pattern := filepath.Join(opts.SysRoot, "devices", "system", "cpu", "cpu0", "cache", "index*")
	dirs, err := filepath.Glob(pattern)
	if err != nil || len(dirs) == 0 {
		b.unavailable("cpu", "cache", fmt.Sprintf("%s matches no cache indexes", pattern))
		return
	}
	sort.Strings(dirs)
	cache := map[string]int{}
	for _, dir := range dirs {
		level, ok := sysReadTrimmed(filepath.Join(dir, "level"))
		if !ok || level == "" {
			continue
		}
		sizeKB, ok := sysReadSizeKB(filepath.Join(dir, "size"))
		if !ok {
			b.unavailable("cpu", "cache", fmt.Sprintf("%s/size is missing or unparsable", dir))
			continue
		}
		key := "L" + level
		if kind, ok := sysReadTrimmed(filepath.Join(dir, "type")); ok {
			switch strings.ToLower(kind) {
			case "data":
				key += "d"
			case "instruction":
				key += "i"
			}
		}
		cache[key] = sizeKB
	}
	if len(cache) > 0 {
		b.CPU.CacheKB = cache
	}
}

// collectSystemNUMANodes reads the NUMA node layout, including each node's CPU
// list and memory size.
func collectSystemNUMANodes(opts *Options, b *Baseline) {
	pattern := filepath.Join(opts.SysRoot, "devices", "system", "node", "node*")
	dirs, err := filepath.Glob(pattern)
	if err != nil || len(dirs) == 0 {
		b.unavailable("cpu", "numa", fmt.Sprintf("%s matches no NUMA nodes", pattern))
		return
	}
	nodes := make([]NUMANode, 0, len(dirs))
	for _, dir := range dirs {
		id, convErr := strconv.Atoi(strings.TrimPrefix(filepath.Base(dir), "node"))
		if convErr != nil {
			continue
		}
		node := NUMANode{ID: id}
		if cpus, ok := sysReadTrimmed(filepath.Join(dir, "cpulist")); ok {
			node.CPUs = cpus
		}
		if total, free, ok := sysReadNUMAMeminfo(filepath.Join(dir, "meminfo")); ok {
			node.MemTotalKB = total
			node.MemFreeKB = free
		}
		nodes = append(nodes, node)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	if len(nodes) > 0 {
		b.CPU.NUMA = nodes
	}
}

// collectSystemMemory reads /proc/meminfo and optionally dmidecode DIMM details.
func collectSystemMemory(ctx context.Context, opts *Options, b *Baseline) {
	mem := &b.Memory
	mem.Source = "procfs"

	infoPath := filepath.Join(opts.ProcRoot, "meminfo")
	data, err := os.ReadFile(infoPath)
	if err != nil {
		b.unavailable("memory", "", fmt.Sprintf("%s is not readable: %v", infoPath, err))
	} else if values := sysParseMeminfo(data); len(values) == 0 {
		b.unavailable("memory", "", fmt.Sprintf("%s contains no key: value pairs", infoPath))
	} else {
		assign := func(key string, dst *uint64) {
			if value, ok := values[key]; ok {
				*dst = value
				return
			}
			b.unavailable("memory", key, fmt.Sprintf("%s has no %s entry", infoPath, key))
		}
		assign("MemTotal", &mem.TotalKB)
		assign("MemFree", &mem.FreeKB)
		assign("MemAvailable", &mem.AvailableKB)
		assign("SwapTotal", &mem.SwapTotalKB)
		assign("SwapFree", &mem.SwapFreeKB)
	}

	if opts.IncludeDMI {
		collectSystemDIMMs(ctx, opts, b)
	}
}

// collectSystemDIMMs runs dmidecode for memory-device details. A failure is
// expected without root and only adds an Unavailable entry.
func collectSystemDIMMs(ctx context.Context, opts *Options, b *Baseline) {
	if opts.Run == nil {
		b.unavailable("memory", "dimms", "IncludeDMI is set but no command runner is configured")
		return
	}
	if err := ctx.Err(); err != nil {
		b.unavailable("memory", "dimms", fmt.Sprintf("dmidecode skipped: %v", err))
		return
	}
	out, err := opts.Run.Run(ctx, "dmidecode", "-t", "memory")
	if err != nil {
		b.unavailable("memory", "dimms", fmt.Sprintf("dmidecode -t memory failed: %v", err))
		return
	}
	dimms := sysParseDMIDecodeMemory(out)
	if len(dimms) == 0 {
		b.unavailable("memory", "dimms", "dmidecode reported no populated memory devices")
		return
	}
	b.Memory.DIMMs = dimms
	b.Memory.Source = "procfs+dmidecode"
}

// collectSystemPCI enumerates /sys/bus/pci/devices.
func collectSystemPCI(opts *Options, b *Baseline) {
	pattern := filepath.Join(opts.SysRoot, "bus", "pci", "devices", "*")
	dirs, err := filepath.Glob(pattern)
	if err != nil {
		b.unavailable("pci", "", fmt.Sprintf("cannot enumerate %s: %v", pattern, err))
		return
	}
	if len(dirs) == 0 {
		b.unavailable("pci", "", fmt.Sprintf("%s matches no PCI devices (not a PCI host?)", pattern))
		return
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		slot := filepath.Base(dir)
		vendor, _ := sysReadTrimmed(filepath.Join(dir, "vendor"))
		device, _ := sysReadTrimmed(filepath.Join(dir, "device"))
		if vendor == "" && device == "" {
			b.unavailable("pci", slot, fmt.Sprintf("%s has neither a vendor nor a device id", dir))
			continue
		}
		pci := PCIDevice{Slot: slot, VendorID: vendor, DeviceID: device}
		if class, ok := sysReadTrimmed(filepath.Join(dir, "class")); ok {
			pci.Class = class
		}
		pci.Driver = sysReadLinkName(filepath.Join(dir, "driver"))
		if speed, ok := sysReadTrimmed(filepath.Join(dir, "current_link_speed")); ok {
			pci.LinkSpeed = speed
		}
		if width, ok := sysReadTrimmed(filepath.Join(dir, "current_link_width")); ok {
			pci.LinkWidth = width
		}
		if node, ok := sysReadInt(filepath.Join(dir, "numa_node")); ok && node >= 0 {
			pci.NUMANode = NUMAOf(node)
		}
		// Ascend NPUs are Huawei PCI functions (vendor 0x19e5). Class codes are
		// the base class/subclass: 0x0200 is a network controller, 0x0108 is
		// non-volatile memory and 0x0106 is SATA.
		pci.IsNPU = strings.EqualFold(pci.VendorID, "0x19e5")
		class := strings.TrimPrefix(strings.ToLower(pci.Class), "0x")
		pci.IsNet = strings.HasPrefix(class, "0200")
		pci.IsStorage = strings.HasPrefix(class, "0108") || strings.HasPrefix(class, "0106")
		b.PCI = append(b.PCI, pci)
	}
}

// collectSystemNet enumerates /sys/class/net and cross-references RDMA devices
// by their parent PCI slot.
func collectSystemNet(opts *Options, b *Baseline) {
	pattern := filepath.Join(opts.SysRoot, "class", "net", "*")
	dirs, err := filepath.Glob(pattern)
	if err != nil {
		b.unavailable("net", "", fmt.Sprintf("cannot enumerate %s: %v", pattern, err))
		return
	}
	if len(dirs) == 0 {
		b.unavailable("net", "", fmt.Sprintf("%s matches no network interfaces", pattern))
		return
	}
	rdmaBySlot := sysRDMABySlot(opts)
	sort.Strings(dirs)
	for _, dir := range dirs {
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		iface := NetIf{Name: filepath.Base(dir), Source: "sysfs"}
		if mac, ok := sysReadTrimmed(filepath.Join(dir, "address")); ok {
			iface.MAC = mac
		}
		if mtu, ok := sysReadInt(filepath.Join(dir, "mtu")); ok {
			iface.MTU = mtu
		}
		if state, ok := sysReadTrimmed(filepath.Join(dir, "operstate")); ok {
			iface.OperState = state
		}
		if speed, ok := sysReadInt64(filepath.Join(dir, "speed")); ok && speed > 0 {
			iface.SpeedMbps = speed
		}
		if duplex, ok := sysReadTrimmed(filepath.Join(dir, "duplex")); ok {
			iface.Duplex = duplex
		}
		if slot := sysLinkSlot(filepath.Join(dir, "device")); slot != "" {
			iface.PCISlot = slot
			iface.Driver = sysReadLinkName(filepath.Join(dir, "device", "driver"))
			if node, ok := sysReadInt(filepath.Join(dir, "device", "numa_node")); ok && node >= 0 {
				iface.NUMANode = NUMAOf(node)
			}
		}
		if name, ok := rdmaBySlot[iface.PCISlot]; ok && iface.PCISlot != "" {
			iface.IsRDMA = true
			iface.RDMADevice = name
		}
		b.Net = append(b.Net, iface)
	}
}

// collectSystemDisk enumerates /sys/block and best-effort matches mount points
// from /proc/mounts.
func collectSystemDisk(opts *Options, b *Baseline) {
	pattern := filepath.Join(opts.SysRoot, "block", "*")
	dirs, err := filepath.Glob(pattern)
	if err != nil {
		b.unavailable("disk", "", fmt.Sprintf("cannot enumerate %s: %v", pattern, err))
		return
	}
	if len(dirs) == 0 {
		b.unavailable("disk", "", fmt.Sprintf("%s matches no block devices", pattern))
		return
	}
	mounts := sysReadMounts(filepath.Join(opts.ProcRoot, "mounts"))
	sort.Strings(dirs)
	for _, dir := range dirs {
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		name := filepath.Base(dir)
		disk := DiskDevice{Name: name}
		if sectors, ok := sysReadUint(filepath.Join(dir, "size")); ok && sectors > 0 {
			bytes := float64(sectors) * sysDiskSectorBytes
			// Report GiB but keep the schema's GB label, rounded to three
			// decimals so the JSON stays readable.
			disk.SizeGB = math.Round(bytes/(1024*1024*1024)*1000) / 1000
		} else {
			b.unavailable("disk", name+".size", fmt.Sprintf("%s/size is missing or not a sector count", dir))
		}
		if model, ok := sysReadTrimmed(filepath.Join(dir, "device", "model")); ok && model != "" {
			disk.Model = model
		}
		// rotational has no omitempty in the schema, so an unreadable value must
		// not silently masquerade as an SSD.
		if rotational, ok := sysReadUint(filepath.Join(dir, "queue", "rotational")); ok {
			disk.Rotational = rotational == 1
		} else {
			b.unavailable("disk", name+".rotational", fmt.Sprintf("%s/queue/rotational is missing", dir))
		}
		for _, mount := range mounts {
			if sysMountMatchesDisk(mount.device, name) {
				disk.Mounts = append(disk.Mounts, mount.point)
			}
		}
		sort.Strings(disk.Mounts)
		disk.Mounts = sysUniqueStrings(disk.Mounts)
		b.Disk = append(b.Disk, disk)
	}
}

// sysRootedPath resolves an absolute path against RootPrefix. An empty prefix
// means the live filesystem, so the result must stay rooted even though the
// caller passes the path without a leading separator ("etc/os-release").
func sysRootedPath(prefix, absolute string) string {
	relative := strings.TrimLeft(filepath.FromSlash(absolute), `/\`)
	if prefix == "" {
		return string(filepath.Separator) + relative
	}
	return filepath.Join(prefix, relative)
}

// sysReadTrimmed returns a file's contents with surrounding whitespace removed.
func sysReadTrimmed(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(data)), true
}

// sysReadUint parses a decimal unsigned integer from a sysfs/procfs file.
func sysReadUint(path string) (uint64, bool) {
	value, ok := sysReadTrimmed(path)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// sysReadInt parses a decimal signed integer from a sysfs/procfs file.
func sysReadInt(path string) (int, bool) {
	value, ok := sysReadTrimmed(path)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// sysReadInt64 parses a 64-bit signed integer, used for link speed.
func sysReadInt64(path string) (int64, bool) {
	value, ok := sysReadTrimmed(path)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// sysReadFreqMHz converts a cpufreq attribute in kHz to MHz.
func sysReadFreqMHz(path string) (int, bool) {
	khz, ok := sysReadUint(path)
	if !ok || khz == 0 {
		return 0, false
	}
	return int(khz / 1000), true
}

// sysReadSizeKB parses a cache size such as "48K", "2048K" or "64M" into KB.
func sysReadSizeKB(path string) (int, bool) {
	raw, ok := sysReadTrimmed(path)
	if !ok || raw == "" {
		return 0, false
	}
	text := strings.ToUpper(raw)
	multiplier := 1.0
	digits := text
	switch text[len(text)-1] {
	case 'K':
		digits = text[:len(text)-1]
	case 'M':
		digits = text[:len(text)-1]
		multiplier = 1024
	case 'G':
		digits = text[:len(text)-1]
		multiplier = 1024 * 1024
	}
	number, err := strconv.ParseFloat(strings.TrimSpace(digits), 64)
	if err != nil || number < 0 || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	return int(number * multiplier), true
}

// sysReadUptime parses the first field of /proc/uptime (seconds, fractional).
func sysReadUptime(path string) (uint64, bool) {
	value, ok := sysReadTrimmed(path)
	if !ok || value == "" {
		return 0, false
	}
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return 0, false
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || seconds < 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, false
	}
	return uint64(seconds), true
}

// sysKernelRelease returns the kernel release from /proc/version, falling back
// to /proc/sys/kernel/osrelease.
func sysKernelRelease(procRoot string) string {
	if data, err := os.ReadFile(filepath.Join(procRoot, "version")); err == nil {
		fields := strings.Fields(string(data))
		if len(fields) >= 3 && fields[0] == "Linux" && fields[1] == "version" {
			return fields[2]
		}
	}
	if release, ok := sysReadTrimmed(filepath.Join(procRoot, "sys", "kernel", "osrelease")); ok && release != "" {
		return release
	}
	return ""
}

// sysParseOSRelease extracts NAME and VERSION (or VERSION_ID) from os-release.
// Values may be single- or double-quoted; comments and malformed lines are
// ignored rather than treated as errors.
func sysParseOSRelease(path string) (string, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	var name, version, versionID string
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		value = sysUnquote(strings.TrimSpace(value))
		switch strings.TrimSpace(key) {
		case "NAME":
			if name == "" {
				name = value
			}
		case "VERSION":
			if version == "" {
				version = value
			}
		case "VERSION_ID":
			if versionID == "" {
				versionID = value
			}
		}
	}
	if version == "" {
		version = versionID
	}
	return name, version, nil
}

// sysUnquote removes one matching pair of surrounding quotes.
func sysUnquote(value string) string {
	if len(value) >= 2 {
		first, last := value[0], value[len(value)-1]
		if (first == '"' && last == '"') || (first == '\'' && last == '\'') {
			return value[1 : len(value)-1]
		}
	}
	return value
}

// sysParseCPUBlocks splits /proc/cpuinfo into per-processor key/value maps.
// Blocks are normally separated by blank lines; a repeated "processor" key
// without a blank line also starts a new block.
func sysParseCPUBlocks(data []byte) []map[string]string {
	var blocks []map[string]string
	current := map[string]string{}
	flush := func() {
		if len(current) == 0 {
			return
		}
		blocks = append(blocks, current)
		current = map[string]string{}
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			flush()
			continue
		}
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" {
			continue
		}
		if key == "processor" {
			if _, exists := current["processor"]; exists {
				flush()
			}
		}
		if _, exists := current[key]; !exists {
			current[key] = value
		}
	}
	flush()
	return blocks
}

// sysFirstValue returns the first non-empty value among the given keys.
func sysFirstValue(block map[string]string, keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(block[key]); value != "" {
			return value
		}
	}
	return ""
}

// sysParseMeminfo parses the "Key: value kB" layout of /proc/meminfo.
func sysParseMeminfo(data []byte) map[string]uint64 {
	values := map[string]uint64{}
	for _, rawLine := range strings.Split(string(data), "\n") {
		key, rest, found := strings.Cut(rawLine, ":")
		if !found {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		value, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		values[strings.TrimSpace(key)] = value
	}
	return values
}

// sysReadNUMAMeminfo extracts MemTotal and MemFree from a NUMA node meminfo.
func sysReadNUMAMeminfo(path string) (uint64, uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	var total, free uint64
	saw := false
	for _, rawLine := range strings.Split(string(data), "\n") {
		fields := strings.Fields(rawLine)
		for i := 0; i+1 < len(fields); i++ {
			switch fields[i] {
			case "MemTotal:":
				if value, err := strconv.ParseUint(fields[i+1], 10, 64); err == nil {
					total = value
					saw = true
				}
			case "MemFree:":
				if value, err := strconv.ParseUint(fields[i+1], 10, 64); err == nil {
					free = value
					saw = true
				}
			}
		}
	}
	return total, free, saw
}

// sysParseDMIDecodeMemory parses "dmidecode -t memory" output into DIMMs.
func sysParseDMIDecodeMemory(data []byte) []DIMM {
	var dimms []DIMM
	var block []string
	flush := func() {
		if len(block) == 0 {
			return
		}
		if dimm, ok := sysDIMMFromBlock(block); ok {
			dimms = append(dimms, dimm)
		}
		block = nil
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			flush()
			continue
		}
		block = append(block, line)
	}
	flush()
	return dimms
}

// sysDIMMFromBlock converts one blank-line separated dmidecode block when it
// describes a DMI type 17 Memory Device with an installed module.
func sysDIMMFromBlock(block []string) (DIMM, bool) {
	isMemoryDevice := false
	fields := map[string]string{}
	for i, line := range block {
		if line == "Memory Device" {
			isMemoryDevice = true
			continue
		}
		if i == 0 && strings.Contains(line, "DMI type 17") {
			isMemoryDevice = true
		}
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" || value == "" {
			continue
		}
		if _, exists := fields[key]; !exists {
			fields[key] = value
		}
	}
	if !isMemoryDevice {
		return DIMM{}, false
	}
	sizeMB, ok := sysParseDIMMSize(fields["Size"])
	if !ok {
		return DIMM{}, false
	}
	dimm := DIMM{
		Locator: fields["Locator"],
		SizeMB:  sizeMB,
		Type:    sysCleanDMIValue(fields["Type"]),
		Rank:    sysCleanDMIValue(fields["Rank"]),
		Serial:  sysCleanDMIValue(fields["Serial Number"]),
	}
	if speed, ok := sysParseLeadingInt(fields["Speed"]); ok {
		dimm.SpeedMTs = speed
	}
	return dimm, true
}

// sysParseDIMMSize parses dmidecode sizes such as "32 GB", "16384 MB" or
// "No Module Installed" (which yields false so unpopulated slots are skipped).
func sysParseDIMMSize(raw string) (uint64, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, false
	}
	lowered := strings.ToLower(value)
	for _, marker := range []string{"no module", "not installed", "unknown"} {
		if strings.Contains(lowered, marker) {
			return 0, false
		}
	}
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return 0, false
	}
	number, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || number <= 0 {
		return 0, false
	}
	unit := "MB"
	if len(fields) > 1 {
		unit = strings.ToUpper(fields[1])
	}
	switch unit {
	case "KB":
		number /= 1024
	case "MB":
	case "GB":
		number *= 1024
	case "TB":
		number *= 1024 * 1024
	default:
		return 0, false
	}
	return uint64(math.Round(number)), true
}

// sysParseLeadingInt parses an integer prefix such as "2933 MT/s" -> 2933.
func sysParseLeadingInt(raw string) (int, bool) {
	value := strings.TrimSpace(raw)
	end := 0
	for end < len(value) && value[end] >= '0' && value[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	parsed, err := strconv.Atoi(value[:end])
	if err != nil || parsed <= 0 {
		return 0, false
	}
	return parsed, true
}

// sysCleanDMIValue maps dmidecode's placeholders to an empty value so the
// schema's omitempty keeps meaning "unknown".
func sysCleanDMIValue(value string) string {
	value = strings.TrimSpace(value)
	switch strings.ToLower(value) {
	case "", "unknown", "not specified", "not installed", "no module installed", "none":
		return ""
	}
	return value
}

// sysReadLinkName resolves a sysfs symlink to its base name. A copied or
// synthesised sysfs tree sometimes stores the target in a plain file instead,
// so the file contents are accepted as a fallback; a real sysfs link wins.
func sysReadLinkName(path string) string {
	target, err := os.Readlink(path)
	if err == nil {
		target = strings.TrimRight(target, `/\`)
		if target == "" {
			return ""
		}
		return filepath.Base(target)
	}
	if value, ok := sysReadTrimmed(path); ok && value != "" {
		value = strings.TrimRight(value, `/\`)
		return filepath.Base(value)
	}
	return ""
}

// sysIsPCISlot reports whether a string looks like a PCI address
// (DDDD:BB:DD.F). It keeps a platform-device symlink from being recorded as a
// PCI slot.
func sysIsPCISlot(value string) bool {
	if len(value) != 12 {
		return false
	}
	for i := 0; i < len(value); i++ {
		char := value[i]
		switch i {
		case 4, 7:
			if char != ':' {
				return false
			}
		case 10:
			if char != '.' {
				return false
			}
		default:
			isDigit := char >= '0' && char <= '9'
			isLowerHex := char >= 'a' && char <= 'f'
			isUpperHex := char >= 'A' && char <= 'F'
			if !isDigit && !isLowerHex && !isUpperHex {
				return false
			}
		}
	}
	return true
}

// sysLinkSlot resolves a device link to a PCI slot, or empty when the target is
// not a PCI function.
func sysLinkSlot(path string) string {
	name := sysReadLinkName(path)
	if sysIsPCISlot(name) {
		return name
	}
	return ""
}

// sysRDMABySlot maps a PCI slot to the RDMA device backed by it.
func sysRDMABySlot(opts *Options) map[string]string {
	out := map[string]string{}
	pattern := filepath.Join(opts.SysRoot, "class", "infiniband", "*")
	dirs, err := filepath.Glob(pattern)
	if err != nil {
		return out
	}
	for _, dir := range dirs {
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		if slot := sysLinkSlot(filepath.Join(dir, "device")); slot != "" {
			out[slot] = filepath.Base(dir)
		}
	}
	return out
}

// sysMount is one entry of /proc/mounts.
type sysMount struct {
	device string
	point  string
}

// sysReadMounts parses /proc/mounts, unescaping octal sequences in mount
// points. A missing file yields no mounts.
func sysReadMounts(path string) []sysMount {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var mounts []sysMount
	for _, rawLine := range strings.Split(string(data), "\n") {
		fields := strings.Fields(rawLine)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		mounts = append(mounts, sysMount{
			device: fields[0],
			point:  sysUnescapeMount(fields[1]),
		})
	}
	return mounts
}

// sysUnescapeMount decodes the octal escapes the kernel uses in mount paths.
func sysUnescapeMount(value string) string {
	if !strings.Contains(value, `\`) {
		return value
	}
	replacer := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return replacer.Replace(value)
}

// sysMountMatchesDisk reports whether a mount's device node belongs to the
// named block device, tolerating partitions ("sda1", "nvme0n1p1") but not
// similarly prefixed disks ("sdab").
func sysMountMatchesDisk(device, disk string) bool {
	if !strings.HasPrefix(device, "/dev/") {
		return false
	}
	name := strings.TrimPrefix(device, "/dev/")
	if !strings.HasPrefix(name, disk) {
		return false
	}
	rest := name[len(disk):]
	if rest == "" {
		return true
	}
	if rest[0] >= '0' && rest[0] <= '9' {
		return true
	}
	if rest[0] == 'p' && len(rest) > 1 && rest[1] >= '0' && rest[1] <= '9' {
		return true
	}
	return false
}

// sysUniqueStrings removes duplicates from a sorted slice.
func sysUniqueStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	unique := values[:1]
	for _, value := range values[1:] {
		if value != unique[len(unique)-1] {
			unique = append(unique, value)
		}
	}
	return unique
}

// sysCPUIdentity derives a factual CPU identity from the arm64 cpuinfo fields,
// which carry no "model name". It never invents a marketing name: it reports
// the implementer/part pair the kernel exposes.
func sysCPUIdentity(blocks []map[string]string) string {
	impl, part, variant := "", "", ""
	for _, b := range blocks {
		if impl == "" {
			impl = b["CPU implementer"]
		}
		if part == "" {
			part = b["CPU part"]
		}
		if variant == "" {
			variant = b["CPU variant"]
		}
		if impl != "" && part != "" {
			break
		}
	}
	if impl == "" && part == "" {
		return ""
	}
	vendor := ""
	switch strings.ToLower(strings.TrimSpace(impl)) {
	case "0x48":
		vendor = "HiSilicon"
	case "0x41":
		vendor = "ARM"
	case "0x51":
		vendor = "Qualcomm"
	case "0x43":
		vendor = "Cavium"
	}
	parts := []string{}
	if vendor != "" {
		parts = append(parts, vendor)
	}
	if impl != "" {
		parts = append(parts, "implementer "+impl)
	}
	if part != "" {
		parts = append(parts, "part "+part)
	}
	if variant != "" {
		parts = append(parts, "variant "+variant)
	}
	return strings.Join(parts, " ")
}

// sysTopologyCounts counts sockets and physical cores from sysfs topology.
// /proc/cpuinfo on arm64 has no physical id / core id, so this is the only
// portable way to get a real socket and core count there.
func sysTopologyCounts(opts *Options) (sockets, cores int, ok bool) {
	cpuDirs, err := filepath.Glob(filepath.Join(opts.SysRoot, "devices", "system", "cpu", "cpu[0-9]*"))
	if err != nil || len(cpuDirs) == 0 {
		return 0, 0, false
	}
	pkgs := map[string]struct{}{}
	coreSet := map[string]struct{}{}
	for _, dir := range cpuDirs {
		pkg, okPkg := sysReadTrimmed(filepath.Join(dir, "topology", "physical_package_id"))
		core, okCore := sysReadTrimmed(filepath.Join(dir, "topology", "core_id"))
		if !okPkg || !okCore {
			continue
		}
		pkgs[pkg] = struct{}{}
		coreSet[pkg+"/"+core] = struct{}{}
	}
	if len(pkgs) == 0 || len(coreSet) == 0 {
		return 0, 0, false
	}
	return len(pkgs), len(coreSet), true
}
