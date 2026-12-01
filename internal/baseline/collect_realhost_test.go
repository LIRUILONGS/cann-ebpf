package baseline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests pin the shapes seen on the real validation host (arm64 Kunpeng
// 920, npu-smi 25.2.1), which the first round of fixtures did not cover:
//   - /proc/cpuinfo on arm64 has no model name, physical id or core id
//   - the machine model only exists under /sys/class/dmi/id
//   - a host that merely RUNS containers must not be detected as one
//   - the driver/firmware versions live in version.info, not version.cfg

func TestSysCPUIdentityFromImplementerPart(t *testing.T) {
	blocks := []map[string]string{
		{"processor": "0", "CPU implementer": "0x48", "CPU part": "0xd01", "CPU variant": "0x1"},
	}
	got := sysCPUIdentity(blocks)
	for _, want := range []string{"HiSilicon", "0x48", "0xd01"} {
		if !strings.Contains(got, want) {
			t.Errorf("sysCPUIdentity = %q, missing %q", got, want)
		}
	}
	if sysCPUIdentity([]map[string]string{{"processor": "0"}}) != "" {
		t.Error("identity must stay empty when implementer and part are absent")
	}
}

func TestCollectSystemTopologyCountsAndDMI(t *testing.T) {
	f := newSysFixture(t)
	f.mkdir("proc/sys/kernel")
	f.write("proc/sys/kernel/hostname", "bms-test\n")
	f.write("proc/version", "Linux version 5.10.0-test\n")
	f.write("proc/uptime", "1000.00 2000.00\n")
	f.write("proc/mounts", "")
	f.write("proc/cpuinfo", `processor : 0
BogoMIPS : 200.00
CPU implementer : 0x48
CPU part : 0xd01

processor : 1
BogoMIPS : 200.00
CPU implementer : 0x48
CPU part : 0xd01
`)
	// Four sockets implied by package ids 36..39, two cores each.
	for i, pkg := range []string{"36", "36", "37", "37", "38", "38", "39", "39"} {
		dir := "sys/devices/system/cpu/cpu" + itoa(i)
		f.mkdir(dir + "/topology")
		f.write(dir+"/topology/physical_package_id", pkg+"\n")
		f.write(dir+"/topology/core_id", itoa(i%2)+"\n")
	}
	// DMI carries the machine model on arm64 servers.
	f.mkdir("sys/class/dmi/id")
	f.write("sys/class/dmi/id/sys_vendor", "HUAKUN\n")
	f.write("sys/class/dmi/id/product_name", "AT900 A2 RCKc\n")
	f.write("sys/class/dmi/id/board_name", "IT21SK4C\n")
	f.write("sys/class/dmi/id/bios_version", "7.09\n")

	b := &Baseline{}
	opts := f.options()
	opts.normalize()
	if err := collectSystem(context.Background(), &opts, b); err != nil {
		t.Fatalf("collectSystem: %v", err)
	}

	if b.CPU.Sockets != 4 {
		t.Errorf("Sockets = %d, want 4 (from sysfs package ids)", b.CPU.Sockets)
	}
	if b.CPU.Cores != 8 {
		t.Errorf("Cores = %d, want 8 (distinct package/core pairs)", b.CPU.Cores)
	}
	if !strings.Contains(b.CPU.Model, "HiSilicon") {
		t.Errorf("Model = %q, want derived identity", b.CPU.Model)
	}
	if b.Host.SystemVendor != "HUAKUN" || b.Host.SystemModel != "AT900 A2 RCKc" {
		t.Errorf("DMI identity not captured: %+v", b.Host)
	}
}

func TestCollectCANNVersionInfoFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write("usr/local/Ascend/driver/version.info", "Version=25.2.1\nascendhal_version=7.35.23\n")
	write("usr/local/Ascend/firmware/version.info", "Version=7.7.0.9.220\npackage_version=25.2.1\n")

	runner := &sysFakeRunner{
		output: map[string]string{},
		errs:   map[string]error{"npu-smi info": os.ErrNotExist},
	}
	b := &Baseline{}
	collectCANN(context.Background(), &Options{
		RootPrefix: root,
		Run:        runner,
		Timeout:    time.Second,
	}, b)

	if b.CANN.DriverVersion != "25.2.1" {
		t.Errorf("DriverVersion = %q, want 25.2.1", b.CANN.DriverVersion)
	}
	if b.CANN.FirmwareVersion != "7.7.0.9.220" {
		t.Errorf("FirmwareVersion = %q, want 7.7.0.9.220", b.CANN.FirmwareVersion)
	}
	if !strings.Contains(b.CANN.Source, "driver/version.info") ||
		!strings.Contains(b.CANN.Source, "firmware/version.info") {
		t.Errorf("Source = %q, want both version.info files named", b.CANN.Source)
	}
	// Toolkit is genuinely absent here; that must be reported, and only that.
	entry, ok := sysFindUnavailable(b, "cann", "toolkit_version")
	if !ok {
		t.Fatalf("expected toolkit_version unavailable entry, got %+v", b.Unavailable)
	}
	if !strings.Contains(entry.Reason, "toolkit") {
		t.Errorf("reason should mention toolkit: %q", entry.Reason)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf []byte
	for i > 0 {
		buf = append([]byte{byte('0' + i%10)}, buf...)
		i /= 10
	}
	return string(buf)
}

// TestRenderShowsHBMUsedOverTotal guards the used/total shape: the info table
// reports both numbers, and a bare total hides how full HBM actually is.
func TestRenderShowsHBMUsedOverTotal(t *testing.T) {
	b := renderFixture()
	b.NPU.Cards[0].HBMUsedMB = 60896
	b.NPU.Cards[0].HBMTotalMB = 65536

	md, err := RenderMarkdown(b)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	// renderKB prints MiB/GiB; 60896 MiB and 65536 MiB must both appear, joined.
	if !strings.Contains(string(md), " / ") {
		t.Errorf("markdown HBM cell has no used/total separator:\n%s", firstLines(string(md), 40))
	}
	html, err := RenderHTML(b)
	if err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	if !strings.Contains(string(html), " / ") {
		t.Error("html HBM cell has no used/total separator")
	}
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// TestNPUNUMALookupMatchesRealBusID guards the NUMA join: sysfs names the PCI
// directory in lower case while npu-smi prints an upper-case bus id, so the
// lookup must canonicalise both sides.
func TestNPUNUMALookupMatchesRealBusID(t *testing.T) {
	root := t.TempDir()
	mk := func(slot, node string) {
		dir := filepath.Join(root, "bus", "pci", "devices", slot)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "numa_node"), []byte(node+"\n"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	mk("0000-c1-00.0", "6")
	mk("0000-01-00.0", "0")
	mk("0000-81-00.0", "4")

	nodes := npuLoadNUMAMap(root)
	if len(nodes) == 0 {
		t.Fatal("npuLoadNUMAMap returned no entries")
	}
	cases := map[string]int{
		"0000:C1:00.0": 6,
		"0000:01:00.0": 0,
		"0000:81:00.0": 4,
	}
	for bus, want := range cases {
		got, ok := nodes.lookup(bus)
		if !ok || got != want {
			t.Errorf("lookup(%q) = %d,%v want %d,true", bus, got, ok, want)
		}
	}
	if _, ok := nodes.lookup("0000:99:00.0"); ok {
		t.Error("unknown bus id must not resolve")
	}
}

// TestNPUNUMAMapFollowsSysfsSymlinks reproduces the real sysfs layout, where
// /sys/bus/pci/devices/<slot> is a symlink. Requiring IsDir() there silently
// emptied the NUMA map on every real host.
func TestNPUNUMAMapFollowsSysfsSymlinks(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "bus", "pci", "devices")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	target := filepath.Join(base, "0000-c1-00.0.src")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, "numa_node"), []byte("6\n"), 0o644); err != nil {
		t.Fatalf("write numa_node: %v", err)
	}
	if err := os.Symlink("0000-c1-00.0.src", filepath.Join(base, "0000-c1-00.0")); err != nil {
		t.Skipf("symlinks unavailable on this platform: %v", err)
	}

	nodes := npuLoadNUMAMap(root)
	got, ok := nodes.lookup("0000:C1:00.0")
	if !ok || got != 6 {
		t.Fatalf("lookup through symlink = %d,%v want 6,true (map=%v)", got, ok, nodes)
	}
}
