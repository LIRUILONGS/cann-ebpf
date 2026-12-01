//go:build linux

package metrics

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/rlimit"

	"cann-ebpf/internal/elfutil"
)

// memNetSourceName and memNetRequestedMetrics live in driver_catalog.go, next
// to the rest of the public catalog, so the name and the contract cannot drift.

// memNetKallsymsPath is where symbols are inventoried before load, exactly like
// the driver source: a symbol that is missing or ambiguous is pruned instead of
// failing the collection.
const memNetKallsymsPath = "/proc/kallsyms"

// Probe group ids, copied from mem_net.bpf.c. Part of the C/Go ABI: never
// renumber.
const (
	memNetGroupMemcpyACL  = 1
	memNetGroupMemcpyRT   = 2
	memNetGroupAllocACL   = 3
	memNetGroupFreeACL    = 4
	memNetGroupHalAlloc   = 5
	memNetGroupHalAllocIn = 6
	memNetGroupDevMMAlloc = 7
	memNetGroupIOVAAlloc  = 8
	memNetGroupIOVAFree   = 9
	memNetGroupIOVAPath   = 10
	memNetGroupIOVACache  = 11
	memNetGroupDMAMap     = 12
	memNetGroupSVMMap     = 13
	memNetGroupHuge       = 14
)

// memNetStatsSlots is MEMNET_MAX_PROBES: the stats map is an array indexed by
// group id.
const memNetStatsSlots = 64

// memNetSmallMemcpyBytes is the <1KB cut-off of npu_memcpy_small_pkg_ratio.
// It is bucket 4's upper bound in size_bucket(): 91% of measured memcpys land
// below it, and every one of them still pays for a full 4KB IOVA.
const memNetSmallMemcpyBytes = 1024

// memNetHistBuckets / memNetLatencyBuckets mirror MEMNET_HIST_BUCKETS and the
// dur_bucket() range of mem_net.bpf.c.
const (
	memNetHistBuckets    = 24
	memNetLatencyBuckets = 18
)

// memNetTailBound extends the exported histograms' open +Inf bucket past the
// probe's top boundary, so a value above the last finite bound stays visible in
// the drawn curve instead of being collapsed into the last renderable point.
const memNetTailBound = 1099511627776 // 1 TiB, also 1 TiB nanoseconds

//go:embed bpf/mem_net.bpf.o
var memNetBPFObject []byte

// memNetSilentReason is the metric_status reason shared by the probes measured
// to be silent at steady state. HBM/DDR on the reference host is pre-reserved
// at start-up, so no allocation event exists during a run: a zero there is the
// expected state, not a good result, and must never be charted as one.
const memNetSilentReason = "steady_state_silent: measured 0 activations on 910B2/orinfer; allocation happens once at start-up"

// memNetGroup is one probe group of mem_net.bpf.c. Groups are the unit of
// observability accounting: mem_net.bpf.c counts entries/exits/drops per group,
// so a group whose probes never fired surfaces as
// npu_mem_observability_ok=0 instead of a plausible-looking line of zeros.
type memNetGroup struct {
	ID uint32
	// Name is the human-readable group name.
	Name string
	// Probe is the "probe" label of npu_mem_observability_ok and the
	// npu_mem_probe_* counters.
	Probe string
	// Topic is the prefix of the requested metric names this group feeds.
	Topic string
	// Primary marks the groups whose series carry a tgid label. Every other
	// series is summed across processes to keep cardinality flat.
	Primary bool
	// Silent marks probes measured to fire zero times at steady state on the
	// reference host. Their values are emitted only once the group has counted
	// something; until then the metric is unavailable with SilentReason.
	Silent       bool
	SilentReason string
}

// memNetGroups is the group inventory; its order is the order of the
// npu_mem_observability_ok series.
var memNetGroups = []memNetGroup{
	{ID: memNetGroupMemcpyACL, Name: "memcpy_acl", Probe: "memcpy_acl", Topic: "memcpy", Primary: true},
	{ID: memNetGroupMemcpyRT, Name: "memcpy_rt", Probe: "memcpy_rt", Topic: "memcpy"},
	{ID: memNetGroupIOVAAlloc, Name: "iova_alloc", Probe: "iova_alloc", Topic: "iova_alloc", Primary: true},
	{ID: memNetGroupIOVAPath, Name: "iova_path", Probe: "iova_path", Topic: "iova_slowpath"},
	{ID: memNetGroupIOVAFree, Name: "iova_free", Probe: "iova_free", Topic: "iova_free"},
	{ID: memNetGroupIOVACache, Name: "iova_rcache", Probe: "iova_rcache", Topic: "iova_rcache"},
	{ID: memNetGroupDMAMap, Name: "dma_map", Probe: "dma_map", Topic: "dma_map"},
	{ID: memNetGroupHalAlloc, Name: "hal_alloc", Probe: "hal_alloc", Topic: "hal_alloc"},
	{ID: memNetGroupAllocACL, Name: "alloc_acl", Probe: "alloc_acl", Topic: "acl_alloc"},
	{ID: memNetGroupFreeACL, Name: "free_acl", Probe: "free_acl", Topic: "acl_free"},
	{ID: memNetGroupDevMMAlloc, Name: "devmm_alloc", Probe: "devmm_alloc_pages", Topic: "devmm_alloc",
		Silent: true, SilentReason: memNetSilentReason},
	{ID: memNetGroupHuge, Name: "devmm_huge", Probe: "devmm_alloc_huge_pages.constprop.0", Topic: "devmm_alloc_huge",
		Silent: true, SilentReason: memNetSilentReason},
	{ID: memNetGroupSVMMap, Name: "svm_map", Probe: "devmm_svm_mmap", Topic: "svm_map"},
}

// memNetProbe is one attachable program of mem_net.bpf.c.
type memNetProbe struct {
	Group  uint32
	Symbol string
	// Name is the program id inside the object; it keys attached/failures so
	// one bad program does not take its whole group down.
	Name string
	// Ret is a kretprobe section, otherwise a kprobe entry.
	Ret bool
	// Gate is the entry program of a latency pair. mem_net.bpf.c evaluates
	// is_target_tgid() independently at entry and exit, so an exit without its
	// entry either counts a call without stamping it or splits one call into
	// two half-latency samples. The two are pruned together.
	Gate string
	// Uprobe marks a userspace symbol. CANN's aclrt*/rt*/halMemAlloc layers live
	// in libascendcl.so / libruntime.so / libascend_hal.so, never in
	// /proc/kallsyms, so they must be attached with link.Uprobe against the
	// target's own mapped ELF. Resolving them through kallsyms would prune every
	// one of them as "symbol_not_found".
	Uprobe bool
}

// memNetProbes is every program in mem_net.bpf.c this source attaches.
//
// Deliberately excluded:
//   - hal_alloc_inner: halMemAlloc is a three-instruction forwarder preserving
//     (size, ptr, type), so the wrapper already sees each inner call once.
//   - every network program (G_TCP_SEND .. G_DEV_XMIT): the network layer is a
//     separate source with its own catalog. Attaching them here would produce
//     samples nobody reduces and would double the hook cost.
//   - devmm_alloc_pages / devmm_free_pages: no compiled section exists.
var memNetProbes = []memNetProbe{
	// aclrtMemcpyAsync(void *dst x0, size_t destMax x1, const void *src x2,
	//                  size_t count x3, aclrtMemcpyKind kind x4, stream x5)
	{Group: memNetGroupMemcpyACL, Symbol: "aclrtMemcpyAsync", Name: "enter_aclrt_memcpy", Gate: "enter_aclrt_memcpy", Uprobe: true},
	{Group: memNetGroupMemcpyACL, Symbol: "aclrtMemcpyAsync", Name: "exit_aclrt_memcpy", Ret: true, Gate: "enter_aclrt_memcpy", Uprobe: true},
	{Group: memNetGroupMemcpyRT, Symbol: "rtMemcpyAsync", Name: "enter_rt_memcpy", Gate: "enter_rt_memcpy", Uprobe: true},
	{Group: memNetGroupMemcpyRT, Symbol: "rtMemcpyAsync", Name: "exit_rt_memcpy", Ret: true, Gate: "enter_rt_memcpy", Uprobe: true},
	// halMemAlloc(size_t size x0, void **ptr x1, uint32 type x2)
	{Group: memNetGroupHalAlloc, Symbol: "halMemAlloc", Name: "enter_hal_alloc", Gate: "enter_hal_alloc", Uprobe: true},
	{Group: memNetGroupHalAlloc, Symbol: "halMemAlloc", Name: "exit_hal_alloc", Ret: true, Gate: "enter_hal_alloc", Uprobe: true},
	// aclrtMalloc(void **ptr x0, size_t size x1, aclrtMemMallocPolicy type x2)
	{Group: memNetGroupAllocACL, Symbol: "aclrtMalloc", Name: "enter_aclrt_malloc", Gate: "enter_aclrt_malloc", Uprobe: true},
	{Group: memNetGroupAllocACL, Symbol: "aclrtMalloc", Name: "exit_aclrt_malloc", Ret: true, Gate: "enter_aclrt_malloc", Uprobe: true},
	// Count only: pairing alloc/free needs pointer tracking.
	{Group: memNetGroupFreeACL, Symbol: "aclrtFree", Name: "enter_aclrt_free", Uprobe: true},
	{Group: memNetGroupDevMMAlloc, Symbol: "devmm_alloc_mem", Name: "enter_devmm_alloc", Uprobe: true},
	// iommu_dma_alloc_iova(cookie, size_t size x1, ...) — the cost center.
	{Group: memNetGroupIOVAAlloc, Symbol: "iommu_dma_alloc_iova", Name: "enter_iova_alloc", Gate: "enter_iova_alloc"},
	{Group: memNetGroupIOVAAlloc, Symbol: "iommu_dma_alloc_iova", Name: "exit_iova_alloc", Ret: true, Gate: "enter_iova_alloc"},
	{Group: memNetGroupIOVAPath, Symbol: "alloc_iova", Name: "on_alloc_iova_slow"},
	{Group: memNetGroupIOVAPath, Symbol: "alloc_iova_fast", Name: "on_alloc_iova_fast"},
	{Group: memNetGroupIOVAFree, Symbol: "free_iova", Name: "on_free_iova_slow"},
	{Group: memNetGroupIOVAFree, Symbol: "free_iova_fast", Name: "on_free_iova_fast"},
	{Group: memNetGroupIOVACache, Symbol: "iova_rcache_get", Name: "on_iova_rcache_get"},
	{Group: memNetGroupIOVACache, Symbol: "__iova_rcache_get", Name: "on_iova_rcache_get_inner"},
	{Group: memNetGroupIOVACache, Symbol: "iova_rcache_insert", Name: "on_iova_rcache_insert"},
	{Group: memNetGroupDMAMap, Symbol: "iommu_dma_map_page", Name: "on_iommu_dma_map_page"},
	// The bare name does not attach on the reference kernel; only the
	// .constprop.0 clone does, and it exists once per devmm module. That is
	// ambiguous by design, so this probe is reported, never guessed.
	{Group: memNetGroupHuge, Symbol: "devmm_alloc_huge_pages.constprop.0", Name: "on_devmm_huge_alloc"},
	{Group: memNetGroupSVMMap, Symbol: "devmm_svm_mmap", Name: "on_devmm_svm_mmap"},
}

// memNetSizeBuckets mirrors the 24 upper bounds of size_bucket() in
// mem_net.bpf.c. Buckets 0..3 are 64B wide on purpose: the measured memcpy
// distribution is concentrated below 1KB and that is where the question lives.
var memNetSizeBuckets = []float64{
	64, 128, 256, 512, 1024, 2048, 4096, 8192,
	16384, 32768, 65536, 131072, 262144, 524288, 1048576, 2097152,
	4194304, 8388608, 16777216, 33554432, 67108864, 268435456,
	1073741824, 1099511627776, // 1 TiB: a single finite tail bound
}

// memNetLatencyBounds mirrors dur_bucket() in mem_net.bpf.c. That helper assigns
// bucket 17 to every duration above 1s, and buckets 18..23 are never written.
//
// The Go histogram must still publish exactly memNetHistBuckets (24) bounds,
// because Counts is derived from the map's 24-slot bucket array and
// cann.metrics.v1 requires len(Buckets) == len(Counts). Buckets 18..23 therefore
// get strictly increasing sentinel bounds so the ladder stays valid and
// monotonic: they simply never receive samples. A finite +Inf is deliberately
// avoided because the schema rejects non-finite bounds.
var memNetLatencyBounds = []float64{
	1e3, 2e3, 5e3, 1e4, 2.5e4, 5e4, 1e5, 2.5e5,
	5e5, 1e6, 2.5e6, 5e6, 1e7, 2.5e7, 5e7, 1e8,
	1e9, // bucket 16: dur_bucket() <= 1s
	2.5e9, 5e9, 1e10, 2.5e10, 5e10, 1e11,
	// bucket 17..23 never fire: dur_bucket() returns 17 for everything above 1s.
	// These bounds only keep the published ladder well-formed.
}

// memNetCountKey mirrors struct agg_key byte for byte.
type memNetCountKey struct {
	Group uint32
	Sub   uint32
	TGID  uint32
	Dev   uint32
}

// memNetCountValue mirrors struct agg_value.
type memNetCountValue struct {
	Count uint64
	Bytes uint64
}

// memNetHistValue mirrors struct hist_value. The size histograms reuse SumNS as
// their byte total.
type memNetHistValue struct {
	Buckets [memNetHistBuckets]uint64
	SumNS   uint64
	Count   uint64
}

// memNetStats mirrors struct memnet_stats. The stats map is an array indexed by
// group id, so one slot covers every probe of a group.
type memNetStats struct {
	Entries         uint64
	Exits           uint64
	AggUpdates      uint64
	AggDrops        uint64
	MissingInflight uint64
}

// memNetSymbolResolution is a load-time inventory of one kprobe symbol, the
// same shape driverSymbolResolution uses.
type memNetSymbolResolution struct {
	Count   int
	Modules []string
}

type memNetCountSample struct {
	Key   memNetCountKey
	Value memNetCountValue
}

type memNetHistSample struct {
	Key   memNetCountKey
	Value memNetHistValue
}

// MemNetEBPFSource collects the memory/IOMMU side of the measured bottleneck:
// memcpy size and direction, the IOVA allocation path split, the IOVA rcache
// hit rate and the DMA map amplification. Everything comes from map
// aggregates, so a 14k/s probe costs one hash lookup and one locked add per
// call and nothing is sampled away.
type MemNetEBPFSource struct {
	PIDs     []int
	ProcRoot string
	Every    time.Duration
	Deadline time.Duration

	initOnce          sync.Once
	collection        *ebpf.Collection
	links             []link.Link
	attached          map[string]bool // program name -> attached
	failures          map[string]string
	initErr           error
	symbolResolveErr  string
	closed            bool
	closeMu           sync.Mutex
	deviceUnknownPIDs map[int]struct{}
}

// NewMemNetEBPFSource creates the memory/IOMMU source. Initialization is lazy:
// a missing BPF object, a missing capability or a non-arm64 host becomes
// explicit unavailable status points instead of killing the metrics run.
func NewMemNetEBPFSource(pids []int, interval, timeout time.Duration) *MemNetEBPFSource {
	if interval <= 0 {
		interval = time.Second
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &MemNetEBPFSource{
		PIDs: append([]int(nil), pids...), ProcRoot: "/proc",
		Every: interval, Deadline: timeout,
		attached: make(map[string]bool), failures: make(map[string]string),
		deviceUnknownPIDs: make(map[int]struct{}),
	}
}

func (s *MemNetEBPFSource) Name() string            { return memNetSourceName }
func (s *MemNetEBPFSource) Interval() time.Duration { return s.Every }
func (s *MemNetEBPFSource) Timeout() time.Duration  { return s.Deadline }

func (s *MemNetEBPFSource) ensureInit() {
	s.initOnce.Do(func() {
		if runtime.GOARCH != "arm64" {
			s.initErr = fmt.Errorf("memnet-ebpf requires linux/arm64 (running linux/%s); argument offsets are arm64-specific", runtime.GOARCH)
			return
		}
		spec, err := loadMemNetCollectionSpec()
		if err != nil {
			s.initErr = err
			return
		}
		symbols, symbolErr := readMemNetKernelSymbols(memNetKallsymsPath)
		if symbolErr != nil {
			s.symbolResolveErr = "read " + memNetKallsymsPath + ": " + symbolErr.Error()
		}
		for name, reason := range prepareMemNetCollectionSpec(spec, symbols) {
			s.failures[name] = reason
		}
		if err := rlimit.RemoveMemlock(); err != nil {
			// Not fatal: some hardened hosts pre-set memlock. The load below
			// reports EPERM if the limit is really insufficient.
		}
		collection, err := ebpf.NewCollection(spec)
		if err != nil {
			s.initErr = fmt.Errorf("load memnet BPF collection: %w", err)
			return
		}
		if err := s.configureMaps(collection); err != nil {
			collection.Close()
			s.initErr = err
			return
		}
		for _, probe := range memNetProbes {
			if s.failures[probe.Name] != "" {
				continue // missing or ambiguous symbol was pruned before load
			}
			program := collection.Programs[probe.Name]
			if program == nil {
				s.failures[probe.Name] = "compiled probe program missing"
				continue
			}
			var probeLink link.Link
			switch {
			case probe.Uprobe:
				exe, symErr := s.memNetUprobeTarget(probe.Symbol)
				if symErr != nil {
					s.failures[probe.Name] = "uprobe_unresolved: " + symErr.Error()
					continue
				}
				opts := &link.UprobeOptions{PID: exe.pid}
				switch {
				case probe.Ret:
					probeLink, err = exe.executable.Uretprobe(probe.Symbol, program, opts)
				default:
					probeLink, err = exe.executable.Uprobe(probe.Symbol, program, opts)
				}
			case probe.Ret:
				probeLink, err = link.Kretprobe(probe.Symbol, program, nil)
			default:
				probeLink, err = link.Kprobe(probe.Symbol, program, nil)
			}
			if err != nil {
				kind := "kprobe_attach_failed"
				if probe.Ret {
					kind = "kretprobe_attach_failed"
				}
				if probe.Uprobe {
					kind = "uprobe_attach_failed"
				}
				s.failures[probe.Name] = kind + ": " + err.Error()
				continue
			}
			s.links = append(s.links, probeLink)
			s.attached[probe.Name] = true
		}
		s.collection = collection
	})
}

// configureMaps arms the object and registers the target thread groups.
func (s *MemNetEBPFSource) configureMaps(collection *ebpf.Collection) error {
	pidsMap, ok := collection.Maps["target_pids"]
	if !ok {
		return errors.New("memnet BPF map target_pids not found")
	}
	for _, pid := range s.PIDs {
		if pid <= 0 {
			continue
		}
		if err := pidsMap.Update(uint32(pid), uint8(1), ebpf.UpdateAny); err != nil {
			return fmt.Errorf("register target pid %d in memnet BPF map: %w", pid, err)
		}
	}
	cfgMap, ok := collection.Maps["cfg"]
	if !ok {
		return errors.New("memnet BPF map cfg not found")
	}
	// cfg[0].enabled gates the whole object. The per-argument ABI flags stay 0:
	// mem_net.bpf.c declares them but no probe reads an unverified size
	// register, so userspace must not claim a verification it has not made.
	//
	// The map value is `struct memnet_cfg` (24 bytes: five __u32 plus one
	// __u64). Writing a bare uint32 makes ebpf.Map.Update reject the update
	// with "uint32 doesn't marshal to 24 bytes", which silently leaves the
	// object disabled and every probe dormant.
	enabled := memNetCfg{Enabled: 1}
	if err := cfgMap.Update(uint32(memNetCfgKey), enabled, ebpf.UpdateAny); err != nil {
		return fmt.Errorf("enable memnet BPF cfg: %w", err)
	}
	return nil
}

// memNetCfg mirrors `struct memnet_cfg` in mem_net.bpf.c. Field order and the
// explicit padding must match the C layout exactly; the u64 follows four u32s,
// so the struct is naturally 8-byte aligned at 24 bytes with no padding.
type memNetCfg struct {
	Enabled       uint32
	MemcpyABIOK   uint32
	MallocABIOK   uint32
	HalAllocABIOK uint32
	MinDurationNS uint64
}

const (
	memNetCfgKey = 0
	memNetABIKey = 1
)

// Close detaches all probes. It is idempotent and safe after a failed init.
func (s *MemNetEBPFSource) Close() error {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var firstErr error
	for _, l := range s.links {
		if err := l.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	s.links = nil
	if s.collection != nil {
		s.collection.Close()
		s.collection = nil
	}
	return firstErr
}

// Collect drains the memnet maps. Counters are cumulative; the ratios are
// derived from that same cumulative snapshot, so a ratio and its inputs can
// never disagree.
func (s *MemNetEBPFSource) Collect(ctx context.Context) ([]Point, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.ensureInit()
	if s.initErr != nil {
		return s.unavailablePoints(s.initErr.Error()), []string{"memnet-ebpf: " + s.initErr.Error()}, nil
	}
	collection := s.collection
	if collection == nil {
		return s.unavailablePoints("memnet BPF collection is nil"), []string{"memnet-ebpf: BPF collection is nil"}, nil
	}
	countsMap, ok := collection.Maps["agg"]
	if !ok {
		return s.unavailablePoints("memnet BPF map agg missing"), []string{"memnet-ebpf: BPF map agg missing"}, nil
	}
	sizeMap, ok := collection.Maps["size_hist"]
	if !ok {
		return s.unavailablePoints("memnet BPF map size_hist missing"), []string{"memnet-ebpf: BPF map size_hist missing"}, nil
	}
	histMap, ok := collection.Maps["hist"]
	if !ok {
		return s.unavailablePoints("memnet BPF map hist missing"), []string{"memnet-ebpf: BPF map hist missing"}, nil
	}

	counts, err := readMemNetCounts(countsMap)
	if err != nil {
		return s.statusPoints(), []string{"memnet-ebpf: read agg: " + err.Error()}, nil
	}
	sizes, err := readMemNetHistograms(sizeMap)
	if err != nil {
		return s.statusPoints(), []string{"memnet-ebpf: read size_hist: " + err.Error()}, nil
	}
	latencies, err := readMemNetHistograms(histMap)
	if err != nil {
		return s.statusPoints(), []string{"memnet-ebpf: read hist: " + err.Error()}, nil
	}
	stats, statsErr := readMemNetStats(collection)
	rollup := rollupMemNetCounts(counts)
	rollup.SmallMemcpyOps = smallMemcpyOps(sizes)

	var points []Point
	points = append(points, s.countPoints(rollup)...)
	points = append(points, s.processPoints(rollup)...)
	points = append(points, s.ratioPoints(rollup)...)
	points = append(points, s.sizePoints(sizes)...)
	points = append(points, s.latencyPoints(latencies)...)
	points = append(points, s.statusPoints()...)
	// metricStatus needs the per-probe stats to tell "attached and counted
	// nothing" apart from "attached and never called", so it runs after the read
	// attempt and stays valid when the read failed (nil stats).
	points = append(points, s.metricStatusPoints(rollup, stats)...)

	var warnings []string
	if statsErr != nil {
		warnings = append(warnings, "memnet-ebpf: read stats: "+statsErr.Error())
	} else {
		points = append(points, s.statsPoints(stats)...)
		warnings = append(warnings, memNetProbeWarnings(stats, s.attached)...)
	}
	if s.symbolResolveErr != "" {
		warnings = append(warnings, "memnet-ebpf: "+s.symbolResolveErr+"; kprobe symbols were not pre-filtered")
	}
	for _, probe := range memNetProbes {
		if reason := s.failures[probe.Name]; reason != "" {
			warnings = append(warnings, fmt.Sprintf("memnet-ebpf: %s (%s) not attached: %s", probe.Symbol, probe.Name, reason))
		}
	}
	for _, warning := range memNetAnomalyWarnings(rollup) {
		warnings = append(warnings, "memnet-ebpf: "+warning)
	}
	return points, warnings, nil
}

func readMemNetCounts(m *ebpf.Map) ([]memNetCountSample, error) {
	var out []memNetCountSample
	var key memNetCountKey
	var value memNetCountValue
	iterator := m.Iterate()
	for iterator.Next(&key, &value) {
		out = append(out, memNetCountSample{Key: key, Value: value})
	}
	if err := iterator.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func readMemNetHistograms(m *ebpf.Map) ([]memNetHistSample, error) {
	var out []memNetHistSample
	var key memNetCountKey
	var value memNetHistValue
	iterator := m.Iterate()
	for iterator.Next(&key, &value) {
		if value.Count == 0 {
			continue
		}
		out = append(out, memNetHistSample{Key: key, Value: value})
	}
	if err := iterator.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// readMemNetStats walks the stats array by index. It is an ARRAY map, so
// Iterate order is the index order and unused slots read back as zero.
func readMemNetStats(collection *ebpf.Collection) (map[uint32]memNetStats, error) {
	m, ok := collection.Maps["stats"]
	if !ok {
		return nil, errors.New("BPF map stats not found")
	}
	out := make(map[uint32]memNetStats)
	for key := uint32(0); key < memNetStatsSlots; key++ {
		var value memNetStats
		if err := m.Lookup(key, &value); err != nil {
			return nil, err
		}
		if value == (memNetStats{}) {
			continue
		}
		out[key] = value
	}
	return out, nil
}

func loadMemNetCollectionSpec() (*ebpf.CollectionSpec, error) {
	if len(memNetBPFObject) == 0 {
		return nil, errors.New("memnet-ebpf: embedded BPF object is empty")
	}
	spec, err := ebpf.LoadCollectionSpecFromReader(bytes.NewReader(memNetBPFObject))
	if err != nil {
		return nil, fmt.Errorf("memnet-ebpf: parse embedded BPF object: %w", err)
	}
	return spec, nil
}

func memNetSymbolSet() map[string]struct{} {
	wanted := make(map[string]struct{}, len(memNetProbes))
	for _, probe := range memNetProbes {
		wanted[probe.Symbol] = struct{}{}
	}
	return wanted
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// parseMemNetKernelSymbols inventories only the configured symbols. A symbol
// that appears more than once is ambiguous: tracefs cannot select the intended
// module through cilium/ebpf's kprobe API, and attaching the first match would
// silently measure a module's copy that the workload never calls.
func parseMemNetKernelSymbols(data []byte, wanted map[string]struct{}) map[string]memNetSymbolResolution {
	out := make(map[string]memNetSymbolResolution)
	for _, rawLine := range bytes.Split(data, []byte{10}) {
		fields := strings.Fields(string(rawLine))
		if len(fields) < 3 || (fields[1] != "t" && fields[1] != "T") {
			continue
		}
		name := fields[2]
		if _, ok := wanted[name]; !ok {
			continue
		}
		module := "vmlinux"
		if len(fields) >= 4 {
			module = strings.Trim(fields[3], "[]")
		}
		resolution := out[name]
		resolution.Count++
		if !containsString(resolution.Modules, module) {
			resolution.Modules = append(resolution.Modules, module)
			sort.Strings(resolution.Modules)
		}
		out[name] = resolution
	}
	return out
}

func readMemNetKernelSymbols(path string) (map[string]memNetSymbolResolution, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseMemNetKernelSymbols(data, memNetSymbolSet()), nil
}

func memNetSymbolFailureReason(symbol string, resolution memNetSymbolResolution) string {
	if resolution.Count == 0 {
		return "symbol_not_found: no t/T entry for " + symbol + " in " + memNetKallsymsPath
	}
	modules := append([]string(nil), resolution.Modules...)
	if len(modules) == 0 {
		modules = []string{"unknown"}
	}
	return fmt.Sprintf("ambiguous_kernel_symbol: %s has %d function entries in modules %s; skipped",
		symbol, resolution.Count, strings.Join(modules, ","))
}

// prepareMemNetCollectionSpec clears kprobe AttachTo before load and prunes
// programs whose symbol is missing or ambiguous, returning program name ->
// reason. A nil inventory means /proc/kallsyms was unreadable: keep every
// program and let the explicit link call report the real error.
func prepareMemNetCollectionSpec(spec *ebpf.CollectionSpec, symbols map[string]memNetSymbolResolution) map[string]string {
	failures := make(map[string]string)
	if spec == nil {
		return failures
	}
	for _, program := range spec.Programs {
		if isMemNetKprobeSection(program.SectionName) {
			program.AttachTo = ""
		}
	}
	if symbols == nil {
		return failures
	}
	for _, probe := range memNetProbes {
		// Uprobes are resolved from the target's own ELF mapping at attach time,
		// not from /proc/kallsyms. Filtering them here would prune every CANN
		// userspace probe as "symbol_not_found".
		if probe.Uprobe {
			continue
		}
		if symbols[probe.Symbol].Count == 1 {
			continue
		}
		failures[probe.Name] = memNetSymbolFailureReason(probe.Symbol, symbols[probe.Symbol])
		delete(spec.Programs, probe.Name)
	}
	// An exit whose entry was pruned must go too: without the entry the
	// inflight_args slot is never stamped, so its latency would be missing or
	// misleading while the count still looked healthy.
	for _, probe := range memNetProbes {
		if probe.Gate == "" || failures[probe.Name] != "" {
			continue
		}
		if gateReason := failures[probe.Gate]; gateReason != "" {
			failures[probe.Name] = "latency_gate_pruned: " + gateReason
			delete(spec.Programs, probe.Name)
		}
	}
	return failures
}

func isMemNetKprobeSection(section string) bool {
	return strings.HasPrefix(section, "kprobe/") || strings.HasPrefix(section, "kretprobe/")
}

// memNetUprobeLocation is a userspace symbol resolved to the ELF file that
// defines it and the process whose mapping made it visible.
type memNetUprobeLocation struct {
	executable *link.Executable
	path       string
	pid        int
}

// memNetUprobeTarget finds the ELF that defines symbol among the target PIDs'
// mapped files.
//
// CANN's aclrt*/rtMemcpyAsync/halMemAlloc/devmm_alloc_mem resolve from
// libascendcl.so, libruntime.so, libascend_hal.so and libdrv*.so, which appear
// in /proc/<pid>/maps long before (or instead of) an /usr/local/Ascend path
// that is visible on the host: orinfer commonly runs in a separate mount
// namespace. Reading the map file is therefore the authoritative source, and
// the /proc/<pid>/root prefix is used so the path resolves in the target's own
// namespace rather than the sampler's.
//
// Libraries are probed in a stable order and the symbol is verified with
// elfutil before use, so a library that merely happens to be mapped is never
// guessed at.
func (s *MemNetEBPFSource) memNetUprobeTarget(symbol string) (memNetUprobeLocation, error) {
	procRoot := s.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	var tried []string
	for _, pid := range s.PIDs {
		if pid <= 0 {
			continue
		}
		mapsPath := filepath.Join(procRoot, strconv.Itoa(pid), "maps")
		data, err := os.ReadFile(mapsPath)
		if err != nil {
			tried = append(tried, mapsPath+": "+err.Error())
			continue
		}
		for _, path := range memNetMappedObjects(data) {
			if len(tried) < 8 {
				tried = append(tried, path)
			}
			resolved := filepath.Join(procRoot, strconv.Itoa(pid), "root", path)
			if _, statErr := os.Stat(resolved); statErr != nil {
				continue
			}
			// Resolve reads the ELF symbol table directly (dynamic symbols first,
			// falling back to .symtab) and understands versioned names, so a
			// library that is merely mapped but does not export the symbol is
			// skipped. Only the candidate set of CANN/HAL libraries is parsed,
			// which keeps this fast on a process mapping hundreds of objects.
			if !memNetElfExportsSymbol(resolved, symbol) {
				continue
			}
			executable, openErr := link.OpenExecutable(resolved)
			if openErr != nil {
				continue
			}
			return memNetUprobeLocation{executable: executable, path: resolved, pid: pid}, nil
		}
	}
	if len(tried) == 0 {
		return memNetUprobeLocation{}, fmt.Errorf("no target pid to resolve %q against", symbol)
	}
	return memNetUprobeLocation{}, fmt.Errorf("%q not found in any mapped object of targets %v (searched %d paths, e.g. %s)",
		symbol, s.PIDs, len(tried), strings.Join(tried[:min(4, len(tried))], ", "))
}

// memNetElfExportsSymbol reports whether the ELF at path defines symbol. A read
// failure is treated as "not this file" rather than a hard error: the caller is
// walking a candidate list and only needs to know where the symbol is.
func memNetElfExportsSymbol(path, symbol string) bool {
	symbols, _, err := elfutil.Resolve(path, []string{symbol})
	if err != nil {
		return false
	}
	for _, resolved := range symbols {
		if resolved.Found {
			return true
		}
	}
	return false
}

// memNetMappedObjects returns the distinct absolute paths of mapped files in a
// /proc/<pid>/maps dump, in first-seen order within each priority tier. CANN
// libraries and the driver's userspace HAL are examined first: a busy training
// process maps tens of thousands of objects (kernel.so per fused op), and the
// CANN libraries are typically near the end of the dump.
func memNetMappedObjects(maps []byte) []string {
	seen := make(map[string]struct{})
	var preferred, rest []string
	for _, line := range strings.Split(string(maps), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		path := fields[5]
		if !strings.HasPrefix(path, "/") {
			continue
		}
		if strings.HasSuffix(path, " (deleted)") {
			continue
		}
		if _, dup := seen[path]; dup {
			continue
		}
		seen[path] = struct{}{}
		if isMemNetUprobeCandidate(path) {
			preferred = append(preferred, path)
		} else {
			rest = append(rest, path)
		}
	}
	return append(preferred, rest...)
}

// isMemNetUprobeCandidate reports whether a mapped path is a plausible CANN
// userspace library. Only these are opened and parsed, which keeps the search
// fast on a process that maps thousands of kernel.so objects.
func isMemNetUprobeCandidate(path string) bool {
	if !strings.Contains(path, ".so") {
		return false
	}
	base := path[strings.LastIndex(path, "/")+1:]
	for _, name := range []string{"libascendcl", "libruntime", "libascend_hal", "libdrv", "libdevmm"} {
		if strings.HasPrefix(base, name) {
			return true
		}
	}
	return false
}

func memNetGroupFor(id uint32) (memNetGroup, bool) {
	for _, group := range memNetGroups {
		if group.ID == id {
			return group, true
		}
	}
	return memNetGroup{}, false
}

func memNetProbesOfGroup(id uint32) []memNetProbe {
	var out []memNetProbe
	for _, probe := range memNetProbes {
		if probe.Group == id {
			out = append(out, probe)
		}
	}
	return out
}

func memNetGroupAttached(attached map[string]bool, id uint32) bool {
	for _, probe := range memNetProbesOfGroup(id) {
		if attached[probe.Name] {
			return true
		}
	}
	return false
}

// memNetClampLabelValue keeps a label inside the cann.metrics.v1 256-byte limit.
// Failure reasons are built from filesystem paths and can easily exceed it; a
// point rejected by Validate would drop the entire source's status series, which
// is exactly the signal that must survive.
func memNetClampLabelValue(value string) string {
	const maxLabelValue = 256
	if len(value) <= maxLabelValue {
		return value
	}
	// Trim on a byte boundary and mark it, so a reader knows the text is short.
	const marker = "...(truncated)"
	return value[:maxLabelValue-len(marker)] + marker
}

// memNetGroupFailure joins the distinct failure reasons of a group's programs.
func memNetGroupFailure(failures map[string]string, id uint32) string {
	var reasons []string
	for _, probe := range memNetProbesOfGroup(id) {
		if reason := failures[probe.Name]; reason != "" && !containsString(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	return strings.Join(reasons, "; ")
}

// ---- pure reduction: everything below is unit-tested on any host ----

func memcpyKindLabel(kind uint32) string {
	switch kind {
	case 0:
		return "h2h"
	case 1:
		return "h2d"
	case 2:
		return "d2h"
	case 3:
		return "d2d"
	default:
		return "unknown"
	}
}

func memNetRcacheLabel(sub uint32) string {
	switch sub {
	case 0:
		return "get"
	case 1:
		return "miss"
	case 2:
		return "insert"
	default:
		return "unknown"
	}
}

// memNetIovaPathLabel names the slow/fast split of the path and free groups.
// The label is "route", not "path": cann.metrics.v1 reserves "path" for
// filesystem paths, and a slow/fast route is a different taxonomy.
func memNetIovaPathLabel(sub uint32) string {
	if sub == 1 {
		return "fast"
	}
	return "slow"
}

// memNetHalLabels decodes the in-kernel halMemAlloc type packing: bits 0..7
// policy, bits 8..15 bandwidth class, bits 16..23 p2p. bandwidth/p2p are decoded
// in mem_net.bpf.c so both sides cannot disagree; this only turns the numbers
// back into label values.
func memNetHalLabels(sub uint32) map[string]string {
	labels := map[string]string{
		"kind":   "hal",
		"policy": strconv.FormatUint(uint64(sub&0xff), 10),
	}
	switch (sub >> 8) & 0xff {
	case 0:
		labels["bw"] = "ddr"
	case 1:
		labels["bw"] = "hbm"
	default:
		// Recorded, not guessed: an unknown bandwidth class must stay visible.
		labels["bw"] = "unknown"
	}
	if (sub>>16)&0xff == 1 {
		labels["p2p"] = "true"
	} else {
		labels["p2p"] = "false"
	}
	return labels
}

// memNetSubLabels renders the sub field of one agg sample. Every label is a
// function of the encoding documented in mem_net.bpf.c, never of the value, so
// the result is deterministic.
func memNetSubLabels(group uint32, sub uint32) map[string]string {
	switch group {
	case memNetGroupMemcpyACL, memNetGroupMemcpyRT:
		return map[string]string{"kind": memcpyKindLabel(sub)}
	case memNetGroupHalAlloc:
		return memNetHalLabels(sub)
	case memNetGroupAllocACL, memNetGroupFreeACL:
		return map[string]string{"kind": "acl", "policy": strconv.FormatUint(uint64(sub&0xff), 10)}
	case memNetGroupIOVAAlloc, memNetGroupDMAMap, memNetGroupSVMMap:
		return map[string]string{"kind": "iova"}
	case memNetGroupIOVAPath, memNetGroupIOVAFree:
		return map[string]string{"kind": "iova", "route": memNetIovaPathLabel(sub)}
	case memNetGroupIOVACache:
		return map[string]string{"kind": "iova", "route": memNetRcacheLabel(sub)}
	case memNetGroupDevMMAlloc, memNetGroupHuge:
		// The compiled probes do not read devmm_phy_addr_attr, so the device
		// page type is not known. Recorded as "any", never inferred.
		return map[string]string{"kind": "devmm", "page_type": "any"}
	default:
		return map[string]string{"kind": "unknown"}
	}
}

// memNetRollup is the cumulative map state reduced to the series this source
// emits, keyed by label values so the rendering side stays a plain loop.
type memNetRollup struct {
	MemcpyOps   map[string]uint64 // kind -> ops
	MemcpyBytes map[string]uint64 // kind -> bytes
	// HalOpKeys holds the newest sub per hal key so one key keeps one label set.
	HalOps         map[string]uint64
	HalBytes       map[string]uint64
	HalLabels      map[string]map[string]string
	AclAllocOps    uint64
	AclAllocBytes  uint64
	AclFreeOps     uint64
	IOVAAllocOps   uint64
	IOVAAllocBytes uint64
	IOVAFast       uint64
	IOVASlow       uint64
	IOVAFreeSlow   uint64
	IOVAFreeFast   uint64
	RcacheGet      uint64
	RcacheMiss     uint64
	RcacheInsert   uint64
	DMAMapOps      uint64
	SVMMapOps      uint64
	SVMMapBytes    uint64
	DevMMAllocOps  uint64
	DevMMHugeOps   uint64
	// SmallMemcpyOps is filled from size_hist: the <1KB split is a property of
	// the size buckets, not of agg.
	SmallMemcpyOps uint64
	// ProcessOps holds the primary series (memcpy, iova_alloc) per tgid.
	ProcessOps map[memNetProcessKey]uint64
}

// memNetProcessKey identifies one per-process primary series.
type memNetProcessKey struct {
	Topic string
	TGID  uint32
	Kind  string
}

func newMemNetRollup() memNetRollup {
	return memNetRollup{
		MemcpyOps:   make(map[string]uint64),
		MemcpyBytes: make(map[string]uint64),
		HalOps:      make(map[string]uint64),
		HalBytes:    make(map[string]uint64),
		HalLabels:   make(map[string]map[string]string),
		ProcessOps:  make(map[memNetProcessKey]uint64),
	}
}

// rollupMemNetCounts sums agg samples into per-series totals.
func rollupMemNetCounts(samples []memNetCountSample) memNetRollup {
	out := newMemNetRollup()
	for _, sample := range samples {
		key, value := sample.Key, sample.Value
		switch key.Group {
		case memNetGroupMemcpyACL, memNetGroupMemcpyRT:
			kind := memcpyKindLabel(key.Sub)
			out.MemcpyOps[kind] += value.Count
			out.MemcpyBytes[kind] += value.Bytes
			if kind != "unknown" {
				out.ProcessOps[memNetProcessKey{Topic: "memcpy", TGID: key.TGID, Kind: kind}] += value.Count
			}
		case memNetGroupIOVAAlloc:
			out.IOVAAllocOps += value.Count
			out.IOVAAllocBytes += value.Bytes
			out.ProcessOps[memNetProcessKey{Topic: "iova_alloc", TGID: key.TGID, Kind: "iova"}] += value.Count
		case memNetGroupIOVAPath:
			if key.Sub == 1 {
				out.IOVAFast += value.Count
			} else {
				out.IOVASlow += value.Count
			}
		case memNetGroupIOVAFree:
			if key.Sub == 1 {
				out.IOVAFreeFast += value.Count
			} else {
				out.IOVAFreeSlow += value.Count
			}
		case memNetGroupIOVACache:
			switch key.Sub {
			case 0:
				out.RcacheGet += value.Count
			case 1:
				out.RcacheMiss += value.Count
			case 2:
				out.RcacheInsert += value.Count
			}
		case memNetGroupDMAMap:
			out.DMAMapOps += value.Count
		case memNetGroupHalAlloc:
			labels := memNetHalLabels(key.Sub)
			halKey := labels["policy"] + "|" + labels["bw"] + "|" + labels["p2p"]
			out.HalOps[halKey] += value.Count
			out.HalBytes[halKey] += value.Bytes
			out.HalLabels[halKey] = labels
		case memNetGroupAllocACL:
			out.AclAllocOps += value.Count
			out.AclAllocBytes += value.Bytes
		case memNetGroupFreeACL:
			out.AclFreeOps += value.Count
		case memNetGroupSVMMap:
			out.SVMMapOps += value.Count
			out.SVMMapBytes += value.Bytes
		case memNetGroupDevMMAlloc:
			out.DevMMAllocOps += value.Count
		case memNetGroupHuge:
			out.DevMMHugeOps += value.Count
		}
	}
	return out
}

// memNetTotalMemcpyOps is the denominator of every "per memcpy" ratio: all
// memcpy calls whose kind decoded.
func memNetTotalMemcpyOps(r memNetRollup) uint64 {
	var total uint64
	for kind, count := range r.MemcpyOps {
		if kind == "unknown" {
			continue
		}
		total += count
	}
	return total
}

// smallMemcpyOps sums the size buckets at or below memNetSmallMemcpyBytes. It
// comes from size_hist, so the split stays exact even when agg and size_hist
// were written by different probes of the same group.
func smallMemcpyOps(samples []memNetHistSample) uint64 {
	var total uint64
	for _, sample := range samples {
		if sample.Key.Group != memNetGroupMemcpyACL && sample.Key.Group != memNetGroupMemcpyRT {
			continue
		}
		for i, bound := range memNetSizeBuckets {
			if bound > memNetSmallMemcpyBytes {
				break
			}
			total += sample.Value.Buckets[i]
		}
	}
	return total
}

// ratioValue derives a non-negative, bounded ratio. A zero denominator returns
// ok=false and the caller MUST omit the point: emitting 0 would read as a
// healthy result ("nothing leaks", "the cache always hits") when in fact
// nothing was measured. The numerator is clamped to the denominator so a
// partially attached probe pair cannot produce a ratio above 1.
func ratioValue(num, den float64) (float64, bool) {
	if den <= 0 || num < 0 {
		return 0, false
	}
	value := num / den
	if value > 1 {
		value = 1
	}
	return value, true
}

// memNetRatioGauge is one derived ratio plus the inputs it was derived from.
type memNetRatioGauge struct {
	Name string
	Unit string
	Num  float64
	Den  float64
}

// memNetRatios builds the five derived gauges from one cumulative snapshot.
//
// npu_tcp_retrans_ratio is deliberately absent: the network layer owns it.
func memNetRatios(r memNetRollup) []memNetRatioGauge {
	totalMemcpy := float64(memNetTotalMemcpyOps(r))
	frees := float64(r.IOVAFreeSlow + r.IOVAFreeFast)
	return []memNetRatioGauge{
		// 91% of measured memcpys move <1KB while each still costs a 4KB IOVA.
		{Name: "npu_memcpy_small_pkg_ratio", Unit: "ratio", Num: float64(r.SmallMemcpyOps), Den: totalMemcpy},
		// The rbtree path is the CPU burn: slow/(slow+fast).
		{Name: "npu_iova_slowpath_ratio", Unit: "ratio", Num: float64(r.IOVASlow), Den: float64(r.IOVASlow + r.IOVAFast)},
		// free/alloc. Measured frees are EXACTLY 0 while alloc runs at 14k/s:
		// the magazine is never refilled, so this ratio pinning at 1 is the
		// anomaly, not noise.
		{Name: "npu_iova_leak_ratio", Unit: "ratio", Num: frees, Den: float64(r.IOVAAllocOps)},
		// 1 - miss/get. Measured misses equal gets, i.e. a ~0% hit rate.
		{Name: "npu_iova_rcache_hit_ratio", Unit: "ratio",
			Num: float64(r.RcacheGet - min(r.RcacheMiss, r.RcacheGet)), Den: float64(r.RcacheGet)},
		// map/memcpy. Above 1 means one copy re-maps more than one page.
		{Name: "npu_dma_map_per_memcpy", Unit: "ratio", Num: float64(r.DMAMapOps), Den: totalMemcpy},
	}
}

// memNetAnomalyWarnings explains a ratio that stayed flat at its extreme while
// its denominator kept growing, which is the measured signature of an
// unrefilled cache rather than a healthy steady state.
func memNetAnomalyWarnings(r memNetRollup) []string {
	var warnings []string
	if r.IOVAAllocOps >= 1000 && r.IOVAFreeSlow+r.IOVAFreeFast == 0 {
		warnings = append(warnings, fmt.Sprintf(
			"npu_iova_leak_ratio is 1 with %d IOVA allocations and 0 frees; the rcache magazine is never refilled and every allocation walks the rbtree",
			r.IOVAAllocOps))
	}
	if r.RcacheGet >= 1000 && r.RcacheMiss >= r.RcacheGet {
		warnings = append(warnings, fmt.Sprintf(
			"npu_iova_rcache_hit_ratio is 0 (%d gets, %d misses); the IOVA cache never satisfies a request",
			r.RcacheGet, r.RcacheMiss))
	}
	return warnings
}

// memNetProbeWarnings surfaces probes that are attached but structurally
// losing data: dropped map updates and exits without an entry.
func memNetProbeWarnings(stats map[uint32]memNetStats, attached map[string]bool) []string {
	var warnings []string
	for _, group := range memNetGroups {
		if !memNetGroupAttached(attached, group.ID) {
			continue
		}
		value := stats[group.ID]
		if value.AggDrops > 0 {
			warnings = append(warnings, fmt.Sprintf(
				"memnet-ebpf: probe %s dropped %d map updates (aggregate map or inflight table full); its counters undercount",
				group.Probe, value.AggDrops))
		}
		if value.MissingInflight > 0 {
			warnings = append(warnings, fmt.Sprintf(
				"memnet-ebpf: probe %s saw %d exits without a matching entry; latency samples for those calls are missing",
				group.Probe, value.MissingInflight))
		}
	}
	return warnings
}

// ---- rendering ----

// memNetBaseLabels are the constant labels every point of this source carries.
// Value labels (kind/policy/bw/p2p/path/page_type/probe) are added per series
// and are bounded by ACL enums or group ids, so cardinality stays flat.
func memNetBaseLabels() map[string]string {
	return map[string]string{
		"pid": "all", "tid": "all", "cgroup": "all", "confidence": "probe",
	}
}

func withLabels(base map[string]string, extra map[string]string) map[string]string {
	for name, value := range extra {
		base[name] = value
	}
	return base
}

// memNetPoint stamps the source on a point.
func memNetPoint(point Point) Point {
	point.Source = memNetSourceName
	if point.Device == "" && point.Labels != nil {
		point.Device = point.Labels["device"]
	}
	return point
}

// countPoints renders the counters and totals that carry no process
// attribution.
func (s *MemNetEBPFSource) countPoints(r memNetRollup) []Point {
	points := make([]Point, 0, 48)
	for _, kind := range []string{"h2h", "h2d", "d2h", "d2d", "unknown"} {
		ops, seen := r.MemcpyOps[kind]
		if !seen {
			continue
		}
		labels := withLabels(memNetBaseLabels(), map[string]string{"kind": kind})
		points = append(points,
			memNetPoint(Counter("npu_memcpy_ops_total", "count", float64(ops), labels)),
			memNetPoint(Counter("npu_memcpy_bytes_total", "bytes", float64(r.MemcpyBytes[kind]), labels)),
		)
	}

	halKeys := make([]string, 0, len(r.HalOps))
	for key := range r.HalOps {
		halKeys = append(halKeys, key)
	}
	sort.Strings(halKeys)
	for _, key := range halKeys {
		labels := withLabels(memNetBaseLabels(), r.HalLabels[key])
		points = append(points,
			memNetPoint(Counter("npu_hal_alloc_ops_total", "count", float64(r.HalOps[key]), labels)),
			memNetPoint(Counter("npu_hal_alloc_bytes_total", "bytes", float64(r.HalBytes[key]), labels)),
		)
	}

	// aclrtMalloc runs at ~4.4/s on the reference host and is provably not the
	// bottleneck. The requested series carries no policy label, so the policies
	// are summed rather than split into eight idle series.
	if r.AclAllocOps > 0 {
		labels := withLabels(memNetBaseLabels(), map[string]string{"kind": "acl"})
		points = append(points, memNetPoint(Counter("npu_acl_alloc_ops_total", "count", float64(r.AclAllocOps), labels)))
		if r.AclAllocBytes > 0 {
			points = append(points, memNetPoint(Counter("npu_acl_alloc_bytes_total", "bytes", float64(r.AclAllocBytes), labels)))
		}
	}
	// There is no attachable aclrtMalloc failure probe in mem_net.bpf.c (the
	// ABI flag exists but no return code is read), so a failure count would be a
	// fabricated zero. npu_mem_metric_status reports this metric unavailable.
	if r.AclFreeOps > 0 {
		labels := withLabels(memNetBaseLabels(), map[string]string{"kind": "acl"})
		points = append(points, memNetPoint(Counter("npu_acl_free_ops_total", "count", float64(r.AclFreeOps), labels)))
	}

	if r.IOVAAllocOps > 0 {
		labels := withLabels(memNetBaseLabels(), map[string]string{"kind": "iova"})
		points = append(points,
			memNetPoint(Counter("npu_iova_alloc_ops_total", "count", float64(r.IOVAAllocOps), labels)),
			memNetPoint(Counter("npu_iova_alloc_bytes_total", "bytes", float64(r.IOVAAllocBytes), labels)),
		)
	}
	// The release totals are the anomaly signal, so once the path probes are
	// attached these series are emitted even when both are zero: 0 is the
	// finding (free_iova and free_iova_fast were measured at EXACTLY 0 while
	// alloc_iova_fast ran 218k times in 20s). They are not emitted at all while
	// the probes are unattached, where 0 would be meaningless.
	if memNetGroupAttached(s.attached, memNetGroupIOVAFree) {
		for _, item := range []struct {
			route string
			value uint64
		}{{"slow", r.IOVAFreeSlow}, {"fast", r.IOVAFreeFast}} {
			labels := withLabels(memNetBaseLabels(), map[string]string{"kind": "iova", "route": item.route})
			points = append(points,
				memNetPoint(Counter("npu_iova_free_total", "count", float64(item.value), labels)))
		}
	}
	if r.IOVASlow+r.IOVAFast > 0 {
		labels := withLabels(memNetBaseLabels(), map[string]string{"kind": "iova"})
		points = append(points,
			memNetPoint(Counter("npu_iova_slowpath_total", "count", float64(r.IOVASlow), labels)),
			memNetPoint(Counter("npu_iova_fastpath_total", "count", float64(r.IOVAFast), labels)),
		)
	}
	if r.RcacheGet+r.RcacheMiss+r.RcacheInsert > 0 {
		for _, item := range []struct {
			name  string
			sub   uint32
			value uint64
		}{
			{"npu_iova_rcache_get_total", 0, r.RcacheGet},
			{"npu_iova_rcache_miss_total", 1, r.RcacheMiss},
			{"npu_iova_rcache_insert_total", 2, r.RcacheInsert},
		} {
			labels := withLabels(memNetBaseLabels(), map[string]string{"kind": "iova", "route": memNetRcacheLabel(item.sub)})
			points = append(points, memNetPoint(Counter(item.name, "count", float64(item.value), labels)))
		}
	}
	if r.DMAMapOps > 0 {
		labels := withLabels(memNetBaseLabels(), map[string]string{"kind": "iova"})
		points = append(points, memNetPoint(Counter("npu_dma_map_page_ops_total", "count", float64(r.DMAMapOps), labels)))
	}
	if r.SVMMapOps > 0 {
		labels := withLabels(memNetBaseLabels(), map[string]string{"kind": "svm"})
		points = append(points, memNetPoint(Counter("npu_svm_map_bytes_total", "bytes", float64(r.SVMMapBytes), labels)))
	}
	// Silent groups emit nothing until they have counted something: a zero
	// would be read as "HBM pressure is zero", the exact misreading the
	// observability gauge exists to prevent.
	if r.DevMMAllocOps > 0 {
		labels := withLabels(memNetBaseLabels(), memNetSubLabels(memNetGroupDevMMAlloc, 0))
		points = append(points, memNetPoint(Counter("npu_devmm_alloc_pages_total", "count", float64(r.DevMMAllocOps), labels)))
	}
	if r.DevMMHugeOps > 0 {
		labels := withLabels(memNetBaseLabels(), memNetSubLabels(memNetGroupHuge, 0))
		points = append(points, memNetPoint(Counter("npu_devmm_alloc_huge_total", "count", float64(r.DevMMHugeOps), labels)))
	}
	return points
}

// processPoints renders the per-thread-group primary series: the memcpy rate
// per direction and the IOVA allocation rate, one series per tgid.
func (s *MemNetEBPFSource) processPoints(r memNetRollup) []Point {
	keys := make([]memNetProcessKey, 0, len(r.ProcessOps))
	for key := range r.ProcessOps {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Topic != keys[j].Topic {
			return keys[i].Topic < keys[j].Topic
		}
		if keys[i].TGID != keys[j].TGID {
			return keys[i].TGID < keys[j].TGID
		}
		return keys[i].Kind < keys[j].Kind
	})
	points := make([]Point, 0, len(keys))
	for _, key := range keys {
		labels := s.attributedLabels(key.TGID)
		labels["kind"] = key.Kind
		count := float64(r.ProcessOps[key])
		switch key.Topic {
		case "memcpy":
			points = append(points, memNetPoint(Counter("npu_memcpy_ops_total", "count", count, labels)))
		case "iova_alloc":
			points = append(points, memNetPoint(Counter("npu_iova_alloc_ops_total", "count", count, labels)))
		}
	}
	return points
}

// attributedLabels resolves pid-level attribution for a primary series: the
// tgid itself plus the device its open fds point at. Never a guess: an
// unattributable process is labelled "unknown".
func (s *MemNetEBPFSource) attributedLabels(tgid uint32) map[string]string {
	labels := memNetBaseLabels()
	labels["pid"] = strconv.FormatUint(uint64(tgid), 10)
	labels["tid"] = strconv.FormatUint(uint64(tgid), 10)
	labels["device"] = s.deviceForTGID(int(tgid))
	return labels
}

// deviceForTGID resolves the NPU device a process holds open. Kernel probes see
// the process, not the call's device argument, so the fd set is the only
// available evidence. A process with several davinci nodes is "multi"; one with
// none is "unknown".
func (s *MemNetEBPFSource) deviceForTGID(tgid int) string {
	if tgid <= 0 {
		return "unknown"
	}
	if _, known := s.deviceUnknownPIDs[tgid]; known {
		return "unknown"
	}
	fdDir := filepath.Join(s.ProcRoot, strconv.Itoa(tgid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		s.deviceUnknownPIDs[tgid] = struct{}{}
		return "unknown"
	}
	devices := make(map[string]struct{})
	aux := ""
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(fdDir, entry.Name()))
		if err != nil {
			continue
		}
		device := deviceFromPath(target)
		if strings.HasPrefix(device, "davinci") && device != "davinci_manager" {
			devices[device] = struct{}{}
		} else if aux == "" && (device == "devmm_svm" || device == "hisi_hdc") {
			aux = device
		}
	}
	if len(devices) == 1 {
		for device := range devices {
			return device
		}
	}
	if len(devices) > 1 {
		return "multi"
	}
	if aux != "" {
		return aux
	}
	return "unknown"
}

// ratioPoints renders the derived gauges. A gauge with a zero denominator is
// omitted entirely (ratioValue returns false), never emitted as 0 or NaN.
func (s *MemNetEBPFSource) ratioPoints(r memNetRollup) []Point {
	gauges := memNetRatios(r)
	points := make([]Point, 0, len(gauges))
	for _, gauge := range gauges {
		value, ok := ratioValue(gauge.Num, gauge.Den)
		if !ok {
			continue
		}
		points = append(points, memNetPoint(Gauge(gauge.Name, gauge.Unit, value, memNetBaseLabels())))
	}
	return points
}

// sizePoints renders the size histograms. Size is the dimension that turns
// "memcpy dominates" into "memcpy is 150k copies of 300 bytes".
func (s *MemNetEBPFSource) sizePoints(samples []memNetHistSample) []Point {
	points := make([]Point, 0, len(samples))
	for _, sample := range samples {
		var name string
		labels := memNetBaseLabels()
		switch sample.Key.Group {
		case memNetGroupMemcpyACL, memNetGroupMemcpyRT:
			name = "npu_memcpy_size_bytes"
			labels["kind"] = memcpyKindLabel(sample.Key.Sub)
		case memNetGroupIOVAAlloc:
			// 92% of measured allocations land in [4K,8K): one page each.
			name = "npu_iova_alloc_size_bytes"
			labels["kind"] = "iova"
			labels["device"] = s.deviceForTGID(int(sample.Key.TGID))
		case memNetGroupHalAlloc:
			name = "npu_hal_alloc_size_bytes"
			withLabels(labels, memNetHalLabels(sample.Key.Sub))
		default:
			continue
		}
		hist := memNetHistogram(sample.Value, memNetSizeBuckets)
		points = append(points, memNetPoint(HistogramPoint(name, "bytes", hist, labels)))
	}
	return points
}

// latencyPoints renders the paired-kretprobe latency histograms.
func (s *MemNetEBPFSource) latencyPoints(samples []memNetHistSample) []Point {
	points := make([]Point, 0, len(samples))
	for _, sample := range samples {
		var name string
		labels := memNetBaseLabels()
		switch sample.Key.Group {
		case memNetGroupIOVAAlloc:
			name = "npu_iova_alloc_latency_ns"
			labels["kind"] = "iova"
		case memNetGroupHalAlloc:
			name = "npu_hal_alloc_latency_ns"
			withLabels(labels, memNetHalLabels(sample.Key.Sub))
		default:
			continue
		}
		hist := memNetHistogram(sample.Value, memNetLatencyBounds)
		points = append(points, memNetPoint(HistogramPoint(name, "nanoseconds", hist, labels)))
	}
	return points
}

// memNetHistogram turns in-kernel bucket counters into the schema's cumulative
// form. Bounds are finite; Count carries the exact total including the implicit
// +Inf bucket.
func memNetHistogram(value memNetHistValue, bounds []float64) Histogram {
	counts := make([]int64, len(value.Buckets))
	cumulative := int64(0)
	for i, bucket := range value.Buckets {
		cumulative += int64(bucket)
		counts[i] = cumulative
	}
	// cann.metrics.v1 requires len(Buckets) == len(Counts). The map always has
	// memNetHistBuckets slots, so extra bounds are truncated and missing ones
	// are filled with a strictly increasing sentinel tail. Silently emitting a
	// mismatched histogram would fail Validate and drop the whole series.
	ladder := make([]float64, len(counts))
	last := 0.0
	for i := range ladder {
		if i < len(bounds) && bounds[i] > last {
			ladder[i] = bounds[i]
		} else if i < len(bounds) {
			ladder[i] = bounds[i] // keep the published value even if not monotonic
		} else {
			last = last * 2
			if last <= 0 {
				last = 1
			}
			ladder[i] = last
		}
		last = ladder[i]
	}
	return Histogram{
		Buckets:    ladder,
		Counts:     counts,
		Sum:        float64(value.SumNS),
		Count:      int64(value.Count),
		Cumulative: true,
	}
}

// ---- probe health and availability ----

// statsPoints emits the per-group health counters and npu_mem_observability_ok.
func (s *MemNetEBPFSource) statsPoints(stats map[uint32]memNetStats) []Point {
	points := make([]Point, 0, len(memNetGroups)*4)
	for _, group := range memNetGroups {
		value := stats[group.ID]
		labels := withLabels(memNetBaseLabels(), map[string]string{"probe": group.Probe})
		if memNetGroupAttached(s.attached, group.ID) {
			points = append(points,
				memNetPoint(Counter("npu_mem_probe_entries_total", "count", float64(value.Entries), labels)),
				memNetPoint(Counter("npu_mem_probe_dropped_total", "count", float64(value.AggDrops), labels)),
				memNetPoint(Counter("npu_mem_probe_missing_inflight_total", "count", float64(value.MissingInflight), labels)),
			)
		}
		// 1 only when this group actually counted a call. An attached but silent
		// probe reports 0, which is the one thing that stops a dashboard from
		// reading "no data" as "no problem".
		ok := 0.0
		if value.Entries > 0 {
			ok = 1
		}
		points = append(points, memNetPoint(Gauge("npu_mem_observability_ok", "count", ok, labels)))
	}
	return points
}

// metricStatusPoints follows the driver convention: one npu_mem_metric_status
// gauge per requested metric with status available/unavailable and a reason, so
// "not measured" is never mistaken for "measured zero".
func (s *MemNetEBPFSource) metricStatusPoints(r memNetRollup, stats map[uint32]memNetStats) []Point {
	points := make([]Point, 0, len(memNetRequestedMetrics))
	for _, name := range memNetRequestedMetrics {
		status, reason := s.metricAvailability(name, r, stats)
		labels := withLabels(memNetBaseLabels(), map[string]string{
			"metric": name, "status": status, "reason": memNetClampLabelValue(reason),
		})
		points = append(points, memNetPoint(Gauge("npu_mem_metric_status", "count", 1, labels)))
	}
	return points
}

// metricAvailability derives (status, reason) for one requested metric name.
func (s *MemNetEBPFSource) metricAvailability(name string, r memNetRollup, stats map[uint32]memNetStats) (string, string) {
	switch name {
	case "npu_iova_leak_ratio":
		if !memNetGroupAttached(s.attached, memNetGroupIOVAAlloc) {
			return "unavailable", memNetGroupFailure(s.failures, memNetGroupIOVAAlloc)
		}
		return "available", ""
	case "npu_iova_rcache_hit_ratio":
		if !memNetGroupAttached(s.attached, memNetGroupIOVACache) {
			return "unavailable", memNetGroupFailure(s.failures, memNetGroupIOVACache)
		}
		if r.RcacheGet == 0 {
			// No request was made yet, so the hit rate is undefined rather than
			// zero. The value point is omitted for the same reason.
			return "unavailable", "no_denominator: iova_rcache_get has not counted a request yet"
		}
		return "available", ""
	case "npu_acl_alloc_fail_total":
		// mem_net.bpf.c reads no return code from aclrtMalloc.
		return "unavailable", "abi_unavailable: mem_net.bpf.c does not read the aclrtMalloc return code"
	}
	group, ok := memNetGroupForMetric(name)
	if !ok {
		return "available", ""
	}
	if !memNetGroupAttached(s.attached, group.ID) {
		reason := memNetGroupFailure(s.failures, group.ID)
		if reason == "" {
			reason = "symbol_not_found"
		}
		return "unavailable", reason
	}
	if group.Silent && !memNetGroupCounted(r, group.ID) {
		return "unavailable", group.SilentReason
	}
	if group.Silent || !memNetGroupCounted(r, group.ID) {
		if reason := memNetUncountedReason(group, stats); reason != "" {
			return "unavailable", reason
		}
	}
	return "available", ""
}

// memNetUncountedReason explains why an attached group produced no observation.
// It distinguishes "the probe fired but its calls did not pair" from "the symbol
// never ran", because the remedy differs: the first is a probe-side pairing gap
// (already surfaced by npu_mem_probe_missing_inflight_total), the second is code
// that simply did not execute in this window.
func memNetUncountedReason(group memNetGroup, stats map[uint32]memNetStats) string {
	entries := stats[group.ID].Entries
	if entries > 0 {
		return "no_paired_calls: probe fired " + strconv.FormatUint(entries, 10) +
			" times but the latency pairs did not match, so nothing was counted"
	}
	return "not_called: attached, and the probed symbol ran zero times in this window"
}

// memNetGroupForMetric maps a requested metric to its owning group by the name
// prefixes of mem_net.bpf.c's groups.
//
// The group topics are bare ("acl_alloc", "svm_map") while every requested
// metric carries the npu_ prefix, so the prefix must be stripped before
// comparing. Without that, no metric ever matched a group, every attached metric
// fell through to "available", and an attached-but-uncounted probe was
// indistinguishable from a healthy one.
func memNetGroupForMetric(name string) (memNetGroup, bool) {
	topic := strings.TrimPrefix(name, "npu_")
	// Health series belong to the object, not to one probe.
	if strings.HasPrefix(name, "npu_mem_") {
		return memNetGroup{}, false
	}
	// Prefer the longest matching topic. "devmm_alloc" is a prefix of
	// "devmm_alloc_huge", so first-match would route the huge-page metric to the
	// wrong group and then report it unavailable for another group's reason.
	var best memNetGroup
	bestLen := -1
	for _, group := range memNetGroups {
		if topic == group.Topic || strings.HasPrefix(topic, group.Topic+"_") {
			if len(group.Topic) > bestLen {
				best, bestLen = group, len(group.Topic)
			}
		}
	}
	return best, bestLen >= 0
}

// memNetGroupCounted reports whether a group has produced a usable sample.
func memNetGroupCounted(r memNetRollup, id uint32) bool {
	switch id {
	case memNetGroupMemcpyACL, memNetGroupMemcpyRT:
		return memNetTotalMemcpyOps(r) > 0
	case memNetGroupIOVAAlloc:
		return r.IOVAAllocOps > 0
	case memNetGroupIOVAPath:
		return r.IOVASlow+r.IOVAFast > 0
	case memNetGroupIOVAFree:
		return r.IOVAFreeSlow+r.IOVAFreeFast > 0
	case memNetGroupIOVACache:
		return r.RcacheGet+r.RcacheMiss+r.RcacheInsert > 0
	case memNetGroupDMAMap:
		return r.DMAMapOps > 0
	case memNetGroupHalAlloc:
		var total uint64
		for _, count := range r.HalOps {
			total += count
		}
		return total > 0
	case memNetGroupAllocACL:
		return r.AclAllocOps > 0
	case memNetGroupFreeACL:
		return r.AclFreeOps > 0
	case memNetGroupDevMMAlloc:
		return r.DevMMAllocOps > 0
	case memNetGroupHuge:
		return r.DevMMHugeOps > 0
	case memNetGroupSVMMap:
		return r.SVMMapOps > 0
	default:
		return false
	}
}

// statusPoints emits npu_mem_source_info, the object-level health gauge.
func (s *MemNetEBPFSource) statusPoints() []Point {
	attachedCount, failedCount := 0, 0
	var firstReason string
	for _, probe := range memNetProbes {
		if s.attached[probe.Name] {
			attachedCount++
		}
		if reason := s.failures[probe.Name]; reason != "" {
			failedCount++
			if firstReason == "" {
				firstReason = probe.Name + ": " + reason
			}
		}
	}
	status := "available"
	if attachedCount == 0 {
		status = "unavailable"
	} else if failedCount > 0 {
		status = "degraded"
	}
	labels := withLabels(memNetBaseLabels(), map[string]string{
		"status":          status,
		"probes_attached": strconv.Itoa(attachedCount),
		"probes_failed":   strconv.Itoa(failedCount),
		"arch":            runtime.GOARCH,
		"device":          "host",
		"reason":          memNetClampLabelValue(firstReason),
	})
	return []Point{memNetPoint(Gauge("npu_mem_source_info", "count", 1, labels))}
}

// unavailablePoints marks the whole object unavailable, one npu_mem_metric_status
// point per requested metric, exactly like the driver source does.
func (s *MemNetEBPFSource) unavailablePoints(reason string) []Point {
	infoLabels := withLabels(memNetBaseLabels(), map[string]string{
		"status": "unavailable", "reason": memNetClampLabelValue(reason), "arch": runtime.GOARCH, "device": "host",
	})
	points := []Point{memNetPoint(Gauge("npu_mem_source_info", "count", 1, infoLabels))}
	for _, name := range memNetRequestedMetrics {
		labels := withLabels(memNetBaseLabels(), map[string]string{
			"metric": name, "status": "unavailable", "reason": memNetClampLabelValue(reason),
		})
		points = append(points, memNetPoint(Gauge("npu_mem_metric_status", "count", 1, labels)))
	}
	return points
}

// MemNetProbeSymbols returns the attachable symbol list. Exposed for docs/tests.
func MemNetProbeSymbols() []string {
	out := make([]string, 0, len(memNetProbes))
	for _, probe := range memNetProbes {
		out = append(out, probe.Symbol)
	}
	return out
}
