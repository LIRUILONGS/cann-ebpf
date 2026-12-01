package baseline

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// sysFakeRunner is a CommandRunner that serves canned output and records the
// exact commands it was asked to run.
type sysFakeRunner struct {
	output map[string]string
	errs   map[string]error
	calls  []string
	ctx    context.Context
}

func (r *sysFakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.ctx = ctx
	key := name
	if len(args) > 0 {
		key += " " + strings.Join(args, " ")
	}
	r.calls = append(r.calls, key)
	if err, ok := r.errs[key]; ok {
		return nil, err
	}
	if out, ok := r.output[key]; ok {
		return []byte(out), nil
	}
	return nil, fmt.Errorf("unexpected command %q", key)
}

// sysCtxKey marks the context value used to prove ctx reaches the runner.
type sysCtxKey struct{}

// sysFixture builds a throwaway procfs/sysfs tree under t.TempDir.
type sysFixture struct {
	t    *testing.T
	root string
}

func newSysFixture(t *testing.T) *sysFixture {
	t.Helper()
	return &sysFixture{t: t, root: t.TempDir()}
}

func (f *sysFixture) path(rel string) string {
	return filepath.Join(f.root, filepath.FromSlash(rel))
}

func (f *sysFixture) mkdir(rel string) {
	f.t.Helper()
	if err := os.MkdirAll(f.path(rel), 0o755); err != nil {
		f.t.Fatalf("mkdir %s: %v", rel, err)
	}
}

func (f *sysFixture) write(rel, content string) {
	f.t.Helper()
	path := f.path(rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.t.Fatalf("write %s: %v", path, err)
	}
}

// link records a sysfs symlink as a regular file holding the target. The
// collector accepts that shape so fixtures stay portable to Windows, where
// unprivileged symlink creation is unavailable.
func (f *sysFixture) link(rel, target string) {
	f.t.Helper()
	f.write(rel, target+"\n")
}

func (f *sysFixture) options() Options {
	return Options{
		ProcRoot:   f.path("proc"),
		SysRoot:    f.path("sys"),
		RootPrefix: f.root,
		NoRedact:   true,
	}
}

func runSystemCollector(t *testing.T, opts Options) *Baseline {
	t.Helper()
	opts.normalize()
	b := &Baseline{Schema: SchemaV1}
	if err := collectSystem(context.Background(), &opts, b); err != nil {
		t.Fatalf("collectSystem: %v", err)
	}
	return b
}

func sysFindUnavailable(b *Baseline, section, field string) (Unavailable, bool) {
	for _, entry := range b.Unavailable {
		if entry.Section == section && entry.Field == field {
			return entry, true
		}
	}
	return Unavailable{}, false
}

func sysRequireUnavailable(t *testing.T, b *Baseline, section, field string) Unavailable {
	t.Helper()
	entry, ok := sysFindUnavailable(b, section, field)
	if !ok {
		t.Fatalf("missing unavailable entry for %s/%q; got %+v", section, field, b.Unavailable)
	}
	if strings.TrimSpace(entry.Reason) == "" {
		t.Fatalf("unavailable entry %s/%q has an empty reason", section, field)
	}
	return entry
}

const sysFullCPUInfo = `processor : 0
vendor_id : GenuineIntel
model name : Intel(R) Xeon(R) Platinum 8462Y+
physical id : 0
core id : 0

processor : 1
vendor_id : GenuineIntel
model name : Intel(R) Xeon(R) Platinum 8462Y+
physical id : 0
core id : 0

processor : 2
vendor_id : GenuineIntel
model name : Intel(R) Xeon(R) Platinum 8462Y+
physical id : 1
core id : 0

processor : 3
vendor_id : GenuineIntel
model name : Intel(R) Xeon(R) Platinum 8462Y+
physical id : 1
core id : 0
`

const sysFullMeminfo = `MemTotal:       263843704 kB
MemFree:         12345678 kB
MemAvailable:   200000000 kB
Buffers:          1234567 kB
Cached:          98765432 kB
SwapTotal:       16777212 kB
SwapFree:        16777212 kB
`

const sysFullMounts = `/dev/sda1 /boot ext4 rw,relatime 0 0
/dev/nvme0n1p2 / ext4 rw,relatime 0 0
/dev/nvme0n1p1 /boot/efi vfat rw,relatime 0 0
tmpfs /run tmpfs rw,relatime 0 0
`

// populateFull writes one representative value for every section.
func (f *sysFixture) populateFull() {
	f.write("etc/os-release", `NAME="Ubuntu"
VERSION="22.04.3 LTS (Jammy Jellyfish)"
ID=ubuntu
VERSION_ID="22.04"
`)
	f.write("proc/sys/kernel/hostname", "npu-host-01\n")
	f.write("proc/version", "Linux version 5.15.0-91-generic (buildd@lcy02) (gcc 11.4.0) #101-Ubuntu SMP\n")
	f.write("proc/uptime", "12345.67 98765.43\n")
	f.write("proc/cpuinfo", sysFullCPUInfo)
	f.write("proc/meminfo", sysFullMeminfo)
	f.write("proc/mounts", sysFullMounts)

	f.write("sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_max_freq", "3000000\n")
	f.write("sys/devices/system/cpu/cpu0/cpufreq/cpuinfo_min_freq", "800000\n")
	f.write("sys/devices/system/cpu/cpu0/cpufreq/scaling_cur_freq", "2500000\n")

	f.write("sys/devices/system/cpu/cpu0/cache/index0/level", "1\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index0/type", "Data\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index0/size", "48K\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index1/level", "1\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index1/type", "Instruction\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index1/size", "32K\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index2/level", "2\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index2/type", "Unified\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index2/size", "2048K\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index3/level", "3\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index3/type", "Unified\n")
	f.write("sys/devices/system/cpu/cpu0/cache/index3/size", "64M\n")

	f.write("sys/devices/system/node/node0/cpulist", "0-1\n")
	f.write("sys/devices/system/node/node0/meminfo",
		"Node 0 MemTotal:       16777216 kB\nNode 0 MemFree:         8388608 kB\n")
	f.write("sys/devices/system/node/node1/cpulist", "2-3\n")
	f.write("sys/devices/system/node/node1/meminfo",
		"Node 1 MemTotal:        8388608 kB\nNode 1 MemFree:         4194304 kB\n")

	// Directory names cannot contain ':' on Windows, so the fixture uses '-'
	// in PCI addresses. The slot is opaque to the collector; only the link
	// contents need a real address for the RDMA cross-reference.
	f.write("sys/bus/pci/devices/0000-81-00.0/vendor", "0x19e5\n")
	f.write("sys/bus/pci/devices/0000-81-00.0/device", "0xd801\n")
	f.write("sys/bus/pci/devices/0000-81-00.0/class", "0x120000\n")
	f.write("sys/bus/pci/devices/0000-81-00.0/current_link_speed", "32.0 GT/s PCIe\n")
	f.write("sys/bus/pci/devices/0000-81-00.0/current_link_width", "16\n")
	f.write("sys/bus/pci/devices/0000-81-00.0/numa_node", "0\n")
	f.link("sys/bus/pci/devices/0000-81-00.0/driver", "hisi_hdc")

	f.write("sys/bus/pci/devices/0000-00-1f.6/vendor", "0x8086\n")
	f.write("sys/bus/pci/devices/0000-00-1f.6/device", "0x15bc\n")
	f.write("sys/bus/pci/devices/0000-00-1f.6/class", "0x020000\n")
	f.write("sys/bus/pci/devices/0000-00-1f.6/numa_node", "-1\n")
	f.link("sys/bus/pci/devices/0000-00-1f.6/driver", "ice")

	f.write("sys/class/net/eth0/address", "aa:bb:cc:dd:ee:ff\n")
	f.write("sys/class/net/eth0/mtu", "9000\n")
	f.write("sys/class/net/eth0/operstate", "up\n")
	f.write("sys/class/net/eth0/speed", "100000\n")
	f.write("sys/class/net/eth0/duplex", "full\n")
	f.link("sys/class/net/eth0/device", "0000:00:1f.6")

	f.link("sys/class/infiniband/irdma0/device", "0000:00:1f.6")

	f.write("sys/block/sda/size", "1953525168\n")
	f.write("sys/block/sda/device/model", "ST16000NM001G\n")
	f.write("sys/block/sda/queue/rotational", "1\n")
	f.write("sys/block/nvme0n1/size", "2000409264\n")
	f.write("sys/block/nvme0n1/device/model", "SAMSUNG MZQL23T8HCLS-00A07\n")
	f.write("sys/block/nvme0n1/queue/rotational", "0\n")
}

func sysFindPCI(b *Baseline, slot string) (PCIDevice, bool) {
	for _, device := range b.PCI {
		if device.Slot == slot {
			return device, true
		}
	}
	return PCIDevice{}, false
}

func sysFindDisk(b *Baseline, name string) (DiskDevice, bool) {
	for _, disk := range b.Disk {
		if disk.Name == name {
			return disk, true
		}
	}
	return DiskDevice{}, false
}

func TestCollectSystemFull(t *testing.T) {
	f := newSysFixture(t)
	f.populateFull()
	opts := f.options()
	opts.Now = func() time.Time { return time.Date(2024, 1, 2, 3, 25, 45, 0, time.UTC) }
	b := runSystemCollector(t, opts)

	if b.Host.Hostname != "npu-host-01" {
		t.Fatalf("hostname=%q", b.Host.Hostname)
	}
	if b.Host.OSName != "Ubuntu" || b.Host.OSVersion != "22.04.3 LTS (Jammy Jellyfish)" {
		t.Fatalf("os=%q/%q", b.Host.OSName, b.Host.OSVersion)
	}
	if b.Host.Kernel != "5.15.0-91-generic" {
		t.Fatalf("kernel=%q", b.Host.Kernel)
	}
	if b.Host.Arch != runtime.GOARCH {
		t.Fatalf("arch=%q want %q", b.Host.Arch, runtime.GOARCH)
	}
	if b.Host.UptimeSeconds != 12345 {
		t.Fatalf("uptime=%d", b.Host.UptimeSeconds)
	}
	if b.Host.BootTime != "2024-01-02T00:00:00Z" {
		t.Fatalf("boot_time=%q", b.Host.BootTime)
	}
	if b.Host.Source != "procfs/sysfs" {
		t.Fatalf("host source=%q", b.Host.Source)
	}

	if b.CPU.Model != "Intel(R) Xeon(R) Platinum 8462Y+" || b.CPU.Vendor != "GenuineIntel" {
		t.Fatalf("cpu model/vendor=%q/%q", b.CPU.Model, b.CPU.Vendor)
	}
	if b.CPU.Sockets != 2 || b.CPU.Cores != 2 || b.CPU.Threads != 4 {
		t.Fatalf("cpu sockets/cores/threads=%d/%d/%d", b.CPU.Sockets, b.CPU.Cores, b.CPU.Threads)
	}
	if b.CPU.MaxFreqMHz != 3000 || b.CPU.MinFreqMHz != 800 || b.CPU.CurFreqMHz != 2500 {
		t.Fatalf("cpu freq=%d/%d/%d", b.CPU.MaxFreqMHz, b.CPU.MinFreqMHz, b.CPU.CurFreqMHz)
	}
	wantCache := map[string]int{"L1d": 48, "L1i": 32, "L2": 2048, "L3": 65536}
	if !reflect.DeepEqual(b.CPU.CacheKB, wantCache) {
		t.Fatalf("cpu cache=%v want %v", b.CPU.CacheKB, wantCache)
	}
	if len(b.CPU.NUMA) != 2 {
		t.Fatalf("numa nodes=%+v", b.CPU.NUMA)
	}
	if b.CPU.NUMA[0].ID != 0 || b.CPU.NUMA[0].CPUs != "0-1" ||
		b.CPU.NUMA[0].MemTotalKB != 16777216 || b.CPU.NUMA[0].MemFreeKB != 8388608 {
		t.Fatalf("numa node 0=%+v", b.CPU.NUMA[0])
	}
	if b.CPU.NUMA[1].ID != 1 || b.CPU.NUMA[1].CPUs != "2-3" ||
		b.CPU.NUMA[1].MemTotalKB != 8388608 || b.CPU.NUMA[1].MemFreeKB != 4194304 {
		t.Fatalf("numa node 1=%+v", b.CPU.NUMA[1])
	}

	if b.Memory.TotalKB != 263843704 || b.Memory.FreeKB != 12345678 ||
		b.Memory.AvailableKB != 200000000 {
		t.Fatalf("memory total/free/available=%d/%d/%d",
			b.Memory.TotalKB, b.Memory.FreeKB, b.Memory.AvailableKB)
	}
	if b.Memory.SwapTotalKB != 16777212 || b.Memory.SwapFreeKB != 16777212 {
		t.Fatalf("swap total/free=%d/%d", b.Memory.SwapTotalKB, b.Memory.SwapFreeKB)
	}
	if b.Memory.Source != "procfs" {
		t.Fatalf("memory source=%q", b.Memory.Source)
	}

	if len(b.PCI) != 2 {
		t.Fatalf("pci devices=%+v", b.PCI)
	}
	npu, ok := sysFindPCI(b, "0000-81-00.0")
	if !ok {
		t.Fatalf("npu pci device missing: %+v", b.PCI)
	}
	if npu.VendorID != "0x19e5" || npu.DeviceID != "0xd801" || npu.Class != "0x120000" {
		t.Fatalf("npu ids=%+v", npu)
	}
	if !npu.IsNPU || npu.IsNet || npu.IsStorage {
		t.Fatalf("npu classification=%+v", npu)
	}
	if npu.Driver != "hisi_hdc" || npu.LinkSpeed != "32.0 GT/s PCIe" || npu.LinkWidth != "16" {
		t.Fatalf("npu links=%+v", npu)
	}
	nic, ok := sysFindPCI(b, "0000-00-1f.6")
	if !ok {
		t.Fatalf("nic pci device missing: %+v", b.PCI)
	}
	if !nic.IsNet || nic.IsNPU || nic.IsStorage {
		t.Fatalf("nic classification=%+v", nic)
	}
	if nic.Driver != "ice" {
		t.Fatalf("nic driver=%q", nic.Driver)
	}

	if len(b.Net) != 1 {
		t.Fatalf("net interfaces=%+v", b.Net)
	}
	eth := b.Net[0]
	if eth.Name != "eth0" || eth.MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("net identity=%+v", eth)
	}
	if eth.SpeedMbps != 100000 || eth.MTU != 9000 || eth.OperState != "up" || eth.Duplex != "full" {
		t.Fatalf("net attributes=%+v", eth)
	}
	if eth.PCISlot != "0000:00:1f.6" {
		t.Fatalf("net pci slot=%q", eth.PCISlot)
	}
	if !eth.IsRDMA || eth.RDMADevice != "irdma0" {
		t.Fatalf("net rdma=%+v", eth)
	}
	if eth.Source != "sysfs" {
		t.Fatalf("net source=%q", eth.Source)
	}

	if len(b.Disk) != 2 {
		t.Fatalf("disks=%+v", b.Disk)
	}
	sda, ok := sysFindDisk(b, "sda")
	if !ok {
		t.Fatalf("sda missing: %+v", b.Disk)
	}
	if sda.Model != "ST16000NM001G" || !sda.Rotational {
		t.Fatalf("sda=%+v", sda)
	}
	if math.Abs(sda.SizeGB-931.513) > 0.01 {
		t.Fatalf("sda size_gb=%v", sda.SizeGB)
	}
	if !reflect.DeepEqual(sda.Mounts, []string{"/boot"}) {
		t.Fatalf("sda mounts=%v", sda.Mounts)
	}
	nvme, ok := sysFindDisk(b, "nvme0n1")
	if !ok {
		t.Fatalf("nvme0n1 missing: %+v", b.Disk)
	}
	if nvme.Model != "SAMSUNG MZQL23T8HCLS-00A07" || nvme.Rotational {
		t.Fatalf("nvme0n1=%+v", nvme)
	}
	if math.Abs(nvme.SizeGB-953.869) > 0.01 {
		t.Fatalf("nvme0n1 size_gb=%v", nvme.SizeGB)
	}
	if !reflect.DeepEqual(nvme.Mounts, []string{"/", "/boot/efi"}) {
		t.Fatalf("nvme0n1 mounts=%v", nvme.Mounts)
	}

	if len(b.Unavailable) != 0 {
		t.Fatalf("complete fixture produced unavailable entries: %+v", b.Unavailable)
	}
}

func TestCollectSystemOSRelease(t *testing.T) {
	cases := []struct {
		name          string
		content       string
		omit          bool
		wantName      string
		wantVersion   string
		missingFields []string
	}{
		{
			name: "quoted values with comments",
			content: `# os-release
NAME="Ubuntu"
VERSION="22.04.3 LTS (Jammy Jellyfish)"
ID=ubuntu
VERSION_ID="22.04"
`,
			wantName:    "Ubuntu",
			wantVersion: "22.04.3 LTS (Jammy Jellyfish)",
		},
		{
			name:        "unquoted values",
			content:     "NAME=Kylin\nVERSION=V10 (SP3)\nID=kylin\n",
			wantName:    "Kylin",
			wantVersion: "V10 (SP3)",
		},
		{
			name:        "single quoted values",
			content:     "NAME='EulerOS'\nVERSION='2.0 (SP10)'\n",
			wantName:    "EulerOS",
			wantVersion: "2.0 (SP10)",
		},
		{
			name:        "version falls back to version_id",
			content:     "NAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\n",
			wantName:    "Debian GNU/Linux",
			wantVersion: "12",
		},
		{
			name:          "only id set",
			content:       "ID=ubuntu\n",
			missingFields: []string{"os_name", "os_version"},
		},
		{
			name:          "file missing",
			omit:          true,
			missingFields: []string{"os_release"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSysFixture(t)
			f.mkdir("proc")
			if !tc.omit {
				f.write("etc/os-release", tc.content)
			}
			b := runSystemCollector(t, f.options())
			if b.Host.OSName != tc.wantName {
				t.Fatalf("os_name=%q want %q", b.Host.OSName, tc.wantName)
			}
			if b.Host.OSVersion != tc.wantVersion {
				t.Fatalf("os_version=%q want %q", b.Host.OSVersion, tc.wantVersion)
			}
			for _, field := range tc.missingFields {
				sysRequireUnavailable(t, b, "host", field)
			}
			if len(tc.missingFields) == 0 {
				if _, ok := sysFindUnavailable(b, "host", "os_release"); ok {
					t.Fatalf("unexpected os_release unavailable entry: %+v", b.Unavailable)
				}
			}
		})
	}
}

func TestCollectSystemKernel(t *testing.T) {
	cases := []struct {
		name        string
		version     string
		omitVersion bool
		osrelease   string
		want        string
		unavailable bool
	}{
		{
			name:    "proc version",
			version: "Linux version 5.15.0-91-generic (buildd@lcy02) #101-Ubuntu SMP\n",
			want:    "5.15.0-91-generic",
		},
		{
			name:        "osrelease fallback",
			omitVersion: true,
			osrelease:   "6.6.0-28-generic\n",
			want:        "6.6.0-28-generic",
		},
		{
			name:        "both missing",
			omitVersion: true,
			unavailable: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSysFixture(t)
			f.mkdir("proc")
			if !tc.omitVersion {
				f.write("proc/version", tc.version)
			}
			if tc.osrelease != "" {
				f.write("proc/sys/kernel/osrelease", tc.osrelease)
			}
			b := runSystemCollector(t, f.options())
			if b.Host.Kernel != tc.want {
				t.Fatalf("kernel=%q want %q", b.Host.Kernel, tc.want)
			}
			if tc.unavailable {
				sysRequireUnavailable(t, b, "host", "kernel")
			}
		})
	}
}

func TestCollectSystemCPUInfo(t *testing.T) {
	cases := []struct {
		name        string
		cpuinfo     string
		wantModel   string
		wantVendor  string
		wantThreads int
		wantSockets int
		wantCores   int
		missing     []string
	}{
		{
			name:        "two sockets two cores four threads",
			cpuinfo:     sysFullCPUInfo,
			wantModel:   "Intel(R) Xeon(R) Platinum 8462Y+",
			wantVendor:  "GenuineIntel",
			wantThreads: 4,
			wantSockets: 2,
			wantCores:   2,
		},
		{
			name: "arm64 without topology fields",
			cpuinfo: `processor : 0
BogoMIPS : 48.00
CPU implementer : 0x48
CPU architecture : 8
CPU part : 0xd01

processor : 1
BogoMIPS : 48.00
CPU implementer : 0x48
CPU architecture : 8
CPU part : 0xd01
`,
			wantVendor:  "0x48",
			wantThreads: 2,
			// arm64 cpuinfo has no model name, so the collector reports the
			// implementer/part pair it does have instead of leaving it blank.
			wantModel: "HiSilicon implementer 0x48 part 0xd01",
			missing:   []string{"sockets", "cores"},
		},
		{
			name: "malformed lines ignored",
			cpuinfo: `processor : 0
model name : AMD EPYC 9654 96-Core Processor
physical id : 0
core id : 0
this line has no colon

processor : 1
model name : AMD EPYC 9654 96-Core Processor
physical id : 0
core id : 1
`,
			wantModel:   "AMD EPYC 9654 96-Core Processor",
			wantThreads: 2,
			wantSockets: 1,
			wantCores:   2,
			missing:     []string{"vendor"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSysFixture(t)
			f.write("proc/cpuinfo", tc.cpuinfo)
			b := runSystemCollector(t, f.options())
			if b.CPU.Model != tc.wantModel {
				t.Fatalf("model=%q want %q", b.CPU.Model, tc.wantModel)
			}
			if b.CPU.Vendor != tc.wantVendor {
				t.Fatalf("vendor=%q want %q", b.CPU.Vendor, tc.wantVendor)
			}
			if b.CPU.Threads != tc.wantThreads || b.CPU.Sockets != tc.wantSockets || b.CPU.Cores != tc.wantCores {
				t.Fatalf("threads/sockets/cores=%d/%d/%d want %d/%d/%d",
					b.CPU.Threads, b.CPU.Sockets, b.CPU.Cores,
					tc.wantThreads, tc.wantSockets, tc.wantCores)
			}
			for _, field := range tc.missing {
				sysRequireUnavailable(t, b, "cpu", field)
			}
			if b.CPU.Source != "procfs/sysfs" {
				t.Fatalf("cpu source=%q", b.CPU.Source)
			}
		})
	}
}

func TestCollectSystemMeminfo(t *testing.T) {
	cases := []struct {
		name        string
		content     string
		omit        bool
		wantTotal   uint64
		wantFree    uint64
		wantAvail   uint64
		wantSwapTot uint64
		wantSwapFre uint64
		missing     []string
	}{
		{
			name:        "full",
			content:     sysFullMeminfo,
			wantTotal:   263843704,
			wantFree:    12345678,
			wantAvail:   200000000,
			wantSwapTot: 16777212,
			wantSwapFre: 16777212,
		},
		{
			name:      "memavailable absent",
			content:   "MemTotal: 1024 kB\nMemFree: 512 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n",
			wantTotal: 1024,
			wantFree:  512,
			missing:   []string{"MemAvailable"},
		},
		{
			name:    "file missing",
			omit:    true,
			missing: []string{""},
		},
		{
			name:    "no parseable entries",
			content: "not a meminfo file\n",
			missing: []string{""},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSysFixture(t)
			f.mkdir("proc")
			if !tc.omit {
				f.write("proc/meminfo", tc.content)
			}
			b := runSystemCollector(t, f.options())
			if b.Memory.TotalKB != tc.wantTotal || b.Memory.FreeKB != tc.wantFree ||
				b.Memory.AvailableKB != tc.wantAvail {
				t.Fatalf("memory=%d/%d/%d want %d/%d/%d",
					b.Memory.TotalKB, b.Memory.FreeKB, b.Memory.AvailableKB,
					tc.wantTotal, tc.wantFree, tc.wantAvail)
			}
			if b.Memory.SwapTotalKB != tc.wantSwapTot || b.Memory.SwapFreeKB != tc.wantSwapFre {
				t.Fatalf("swap=%d/%d want %d/%d",
					b.Memory.SwapTotalKB, b.Memory.SwapFreeKB, tc.wantSwapTot, tc.wantSwapFre)
			}
			for _, field := range tc.missing {
				sysRequireUnavailable(t, b, "memory", field)
			}
		})
	}
}

const sysDMIDecodeOutput = `# dmidecode 3.3
Getting SMBIOS data from sysfs.
SMBIOS 3.3.0 present.

Handle 0x0010, DMI type 16, 23 bytes
Physical Memory Array
	Location: System Board Or Motherboard
	Use: System Memory
	Number Of Devices: 3

Handle 0x0021, DMI type 17, 92 bytes
Memory Device
	Array Handle: 0x0010
	Size: 32 GB
	Form Factor: DIMM
	Locator: DIMM_A1
	Bank Locator: P0 CHANNEL A
	Type: DDR4
	Speed: 2933 MT/s
	Manufacturer: Samsung
	Serial Number: 0A1B2C3D
	Rank: 2 Rank

Handle 0x0022, DMI type 17, 92 bytes
Memory Device
	Array Handle: 0x0010
	Size: 16384 MB
	Locator: DIMM_B1
	Type: DDR5
	Speed: 4800 MT/s
	Serial Number: Not Specified
	Rank: Single Rank

Handle 0x0023, DMI type 17, 92 bytes
Memory Device
	Array Handle: 0x0010
	Size: No Module Installed
	Locator: DIMM_C1
`

func TestCollectSystemDMIDecode(t *testing.T) {
	wantDIMMs := []DIMM{
		{Locator: "DIMM_A1", SizeMB: 32768, Type: "DDR4", SpeedMTs: 2933, Rank: "2 Rank", Serial: "0A1B2C3D"},
		{Locator: "DIMM_B1", SizeMB: 16384, Type: "DDR5", SpeedMTs: 4800, Rank: "Single Rank"},
	}
	cases := []struct {
		name        string
		runner      CommandRunner
		wantDIMMs   []DIMM
		unavailable bool
		reasonPart  string
	}{
		{
			name:      "populated",
			runner:    &sysFakeRunner{output: map[string]string{"dmidecode -t memory": sysDMIDecodeOutput}},
			wantDIMMs: wantDIMMs,
		},
		{
			name:        "permission denied",
			runner:      &sysFakeRunner{errs: map[string]error{"dmidecode -t memory": errors.New("permission denied")}},
			unavailable: true,
			reasonPart:  "permission denied",
		},
		{
			name:        "no devices",
			runner:      &sysFakeRunner{output: map[string]string{"dmidecode -t memory": "# dmidecode 3.3\n"}},
			unavailable: true,
			reasonPart:  "no populated memory devices",
		},
		{
			name:        "nil runner",
			unavailable: true,
			reasonPart:  "command runner",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSysFixture(t)
			f.mkdir("proc")
			opts := f.options()
			opts.IncludeDMI = true
			opts.Run = tc.runner
			b := runSystemCollector(t, opts)
			if !reflect.DeepEqual(b.Memory.DIMMs, tc.wantDIMMs) {
				t.Fatalf("dimms=%+v want %+v", b.Memory.DIMMs, tc.wantDIMMs)
			}
			if tc.unavailable {
				entry := sysRequireUnavailable(t, b, "memory", "dimms")
				if !strings.Contains(entry.Reason, tc.reasonPart) {
					t.Fatalf("reason=%q does not contain %q", entry.Reason, tc.reasonPart)
				}
				return
			}
			if _, ok := sysFindUnavailable(b, "memory", "dimms"); ok {
				t.Fatalf("unexpected dimms unavailable entry: %+v", b.Unavailable)
			}
			if b.Memory.Source != "procfs+dmidecode" {
				t.Fatalf("memory source=%q", b.Memory.Source)
			}
		})
	}
}

func TestCollectSystemDMIDecodePassesContext(t *testing.T) {
	f := newSysFixture(t)
	f.mkdir("proc")
	runner := &sysFakeRunner{output: map[string]string{"dmidecode -t memory": sysDMIDecodeOutput}}
	opts := f.options()
	opts.IncludeDMI = true
	opts.Run = runner
	opts.normalize()

	ctx := context.WithValue(context.Background(), sysCtxKey{}, "marker")
	b := &Baseline{Schema: SchemaV1}
	if err := collectSystem(ctx, &opts, b); err != nil {
		t.Fatalf("collectSystem: %v", err)
	}
	if len(runner.calls) != 1 || runner.calls[0] != "dmidecode -t memory" {
		t.Fatalf("runner calls=%v", runner.calls)
	}
	if runner.ctx == nil || runner.ctx.Value(sysCtxKey{}) != "marker" {
		t.Fatalf("context not propagated to the runner: %v", runner.ctx)
	}
}

func TestCollectSystemMissingData(t *testing.T) {
	f := newSysFixture(t)
	f.mkdir("proc")
	b := runSystemCollector(t, f.options())

	if b.Host.Arch != runtime.GOARCH {
		t.Fatalf("arch=%q want %q", b.Host.Arch, runtime.GOARCH)
	}
	if b.Host.Hostname != "" || b.Host.OSName != "" || b.Host.Kernel != "" || b.Host.BootTime != "" {
		t.Fatalf("fabricated host values: %+v", b.Host)
	}
	if b.Host.Source != "procfs/sysfs" {
		t.Fatalf("host source=%q", b.Host.Source)
	}
	if b.CPU.Model != "" || b.CPU.Vendor != "" || b.CPU.Threads != 0 {
		t.Fatalf("fabricated cpu values: %+v", b.CPU)
	}
	if b.Memory.TotalKB != 0 || b.Memory.AvailableKB != 0 {
		t.Fatalf("fabricated memory values: %+v", b.Memory)
	}
	if len(b.PCI) != 0 || len(b.Net) != 0 || len(b.Disk) != 0 {
		t.Fatalf("fabricated devices: pci=%+v net=%+v disk=%+v", b.PCI, b.Net, b.Disk)
	}

	for _, tc := range []struct{ section, field string }{
		{"host", "hostname"},
		{"host", "os_release"},
		{"host", "kernel"},
		{"host", "uptime"},
		{"cpu", ""},
		{"memory", ""},
		{"pci", ""},
		{"net", ""},
		{"disk", ""},
	} {
		sysRequireUnavailable(t, b, tc.section, tc.field)
	}
	for _, entry := range b.Unavailable {
		if strings.TrimSpace(entry.Reason) == "" {
			t.Fatalf("unavailable entry without a reason: %+v", entry)
		}
	}
}

func TestCollectSystemDiskMissingRotational(t *testing.T) {
	f := newSysFixture(t)
	f.mkdir("proc")
	f.write("sys/block/sdb/size", "2048\n")
	f.write("sys/block/sdb/device/model", "VIRTUAL DISK\n")
	// queue/rotational is intentionally absent.
	b := runSystemCollector(t, f.options())

	if len(b.Disk) != 1 {
		t.Fatalf("disks=%+v", b.Disk)
	}
	disk := b.Disk[0]
	if disk.Name != "sdb" || disk.Model != "VIRTUAL DISK" {
		t.Fatalf("disk=%+v", disk)
	}
	if disk.SizeGB <= 0 {
		t.Fatalf("size_gb=%v should not be zero for a readable size", disk.SizeGB)
	}
	if disk.Rotational {
		t.Fatal("rotational=true without a readable queue/rotational")
	}
	sysRequireUnavailable(t, b, "disk", "sdb.rotational")
	sysRequireUnavailable(t, b, "net", "")
}

func TestCollectSystemRootedPath(t *testing.T) {
	prefix := t.TempDir()
	if got, want := sysRootedPath(prefix, "etc/os-release"), filepath.Join(prefix, "etc", "os-release"); got != want {
		t.Fatalf("prefixed path=%q want %q", got, want)
	}
	if got, want := sysRootedPath(prefix, "/etc/os-release"), filepath.Join(prefix, "etc", "os-release"); got != want {
		t.Fatalf("prefixed absolute path=%q want %q", got, want)
	}
	// With no RootPrefix the live filesystem must stay rooted; a relative
	// result here is the bug that silently loses /etc/os-release.
	got := sysRootedPath("", "etc/os-release")
	want := string(filepath.Separator) + filepath.Join("etc", "os-release")
	if got != want {
		t.Fatalf("live path=%q want %q", got, want)
	}
}

func TestCollectSystemUnusableProcRoot(t *testing.T) {
	opts := Options{
		ProcRoot: filepath.Join(t.TempDir(), "missing"),
		SysRoot:  t.TempDir(),
	}
	opts.normalize()
	if err := collectSystem(context.Background(), &opts, &Baseline{}); err == nil {
		t.Fatal("expected an error for a missing proc root")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newSysFixture(t)
	f.mkdir("proc")
	opts = f.options()
	opts.normalize()
	if err := collectSystem(ctx, &opts, &Baseline{}); err == nil {
		t.Fatal("expected an error for a cancelled context")
	}
}
