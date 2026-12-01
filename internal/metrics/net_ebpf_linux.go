//go:build linux

package metrics

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/rlimit"
)

const (
	// netGroupTCPSend etc. (G_TCP_SEND..G_DEV_XMIT) and the G_TCP_RETRANS sub
	// keys are declared in net_ebpf_ratio.go, so the pure status/ratio logic and
	// the tests can reference them on every platform.

	// netHistBuckets (MEMNET_HIST_BUCKETS) and the size_bucket() ladder are
	// declared in net_ebpf_ratio.go so the tests can pin them on any platform.

	netKallsymsPath = "/proc/kallsyms"
)

// netBPFObject embeds the same source object the memory track uses. Each Go
// file embeds it under its OWN variable name so the two loaders stay
// independent: separate collections, separate link sets, no shared init
// order, and no merge conflict in the memory track's file.
var (
	//go:embed bpf/mem_net.bpf.o
	netBPFObject []byte
)

// netProbe is one kprobe compiled into mem_net.bpf.c on the network side.
type netProbe struct {
	ID      int
	Program string
	Symbol  string
	Group   uint32
	Sub     uint32
}

// netProbes is every network program in the object: five single kprobes, no
// kretprobes, no uprobes, no tracepoints. Because there is no enter/exit pair,
// there is no inflight pairing to get wrong, and a failure to attach shows up
// as an explicit "unavailable" status instead of a silent zero.
var netProbes = []netProbe{
	{ID: 1, Program: "on_tcp_sendmsg", Symbol: "tcp_sendmsg", Group: netGroupTCPSend, Sub: 0},
	{ID: 2, Program: "on_tcp_recvmsg", Symbol: "tcp_recvmsg", Group: netGroupTCPRecv, Sub: 0},
	{ID: 3, Program: "on_tcp_retransmit", Symbol: "tcp_retransmit_skb", Group: netGroupTCPRetrans, Sub: netRetransSubRetrans},
	{ID: 4, Program: "on_tcp_enter_loss", Symbol: "tcp_enter_loss", Group: netGroupTCPRetrans, Sub: netRetransSubLoss},
	{ID: 5, Program: "on_dev_queue_xmit", Symbol: "dev_queue_xmit", Group: netGroupDevXmit, Sub: 0},
}

// netHistogramBounds are the finite upper bounds in bytes for the schema's
// npu_tcp_send_size_bytes. The ladder lives in net_ebpf_ratio.go (shared with
// the platform-independent tests) so the BPF, the Go bucket lookup and the
// schema bounds can never disagree.
var netHistogramBounds = netSizeHistogramBounds()

// netAggKey mirrors struct agg_key in mem_net.bpf.c.
type netAggKey struct {
	Group uint32
	Sub   uint32
	TGID  uint32
	Dev   uint32
}

// netAggValue mirrors struct agg_value in mem_net.bpf.c.
type netAggValue struct {
	Count uint64
	Bytes uint64
}

// netAggSample is one agg row already filtered to the network groups.
type netAggSample struct {
	Key   netAggKey
	Value netAggValue
}

// netStatSample is one non-zero probe-group slot of the stats array.
//
// struct memnet_stats in mem_net.bpf.c is shared with the memory track and is
// indexed by group id. Only slot 0..3 of each group's own stats_for() call are
// ever written, so reading the per-group slot is the only way to get a
// meaningful number; reading a single "global" key would report one group's
// drops as if they were the whole object's.
// netStatSample mirrors struct memnet_stats in mem_net.bpf.c, which is FIVE
// __u64 fields. It must stay byte-identical to the C struct: cilium/ebpf
// refuses a Lookup into a smaller destination, so a 4-field mirror makes every
// stats read fail silently and the health/availability gauges never appear.
// Keep in step with memNetStats in memnet_ebpf_linux.go.
type netStatSample struct {
	Entries         uint64
	Exits           uint64
	AggUpdates      uint64
	AggDrops        uint64
	MissingInflight uint64
}

// netSymbol is one kallsyms inventory entry.
type netSymbol struct {
	Count   int
	Modules []string
}

// netEBPFSource observes TCP socket and egress behaviour of the target PIDs
// through kprobes on the host stack.
//
// Why the socket side and not the wire: XDP was ruled out empirically on the
// reference host (hns3 rejects native XDP, and the mlx5 NICS that do support it
// carry no inference traffic), so there is no wire-level hook at all.
//
// Why availability is explicit: at steady state on a single-node deployment
// these probes are DORMANT. orinfer's 12 TCP connections are all 127.0.0.1 and
// HCCN reads 0.00 MB/s on all eight devices, so a counter reading 0 means
// "there is no off-host traffic", not "the network is healthy". The
// npu_net_source_info and npu_net_metric_status gauges are what separate a
// dormant-but-attached probe from one that never attached.
type NetEBPFSource struct {
	PIDs     []int
	ProcRoot string
	Every    time.Duration
	Deadline time.Duration

	initOnce   sync.Once
	collection *ebpf.Collection
	links      []link.Link
	attached   map[int]bool
	failures   map[int]string
	initErr    error
	closed     bool
	closeMu    sync.Mutex

	// sendBaseline holds the last send total the source published for each
	// (tgid, dev) pair. The retransmit ratio is process-scoped and needs the
	// process's own send total as denominator, so the source keeps it rather
	// than assuming the consumer pre-aggregates.
	sendBaseline map[netDevTGID]uint64
	// lastPublished holds the last cumulative value this source published per
	// series identity. agg is keyed by tgid, so a restarted target process
	// creates a fresh zero-valued key while the kernel keeps the old one;
	// publishing the raw value would make the counter go backwards.
	lastPublished map[string]uint64
}

// netDevTGID identifies one network aggregate row.
type netDevTGID struct {
	TGID uint32
	Dev  uint32
}

// NewNetEBPFSource creates a network-side source. Initialization is lazy: a
// missing object, a missing symbol or a denied capability becomes explicit
// unavailable status points instead of aborting the metrics run.
func NewNetEBPFSource(pids []int, interval, timeout time.Duration) *NetEBPFSource {
	if interval <= 0 {
		interval = time.Second
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &NetEBPFSource{
		PIDs: append([]int(nil), pids...), ProcRoot: "/proc",
		Every: interval, Deadline: timeout,
		attached:      make(map[int]bool),
		failures:      make(map[int]string),
		sendBaseline:  make(map[netDevTGID]uint64),
		lastPublished: make(map[string]uint64),
	}
}

func (s *NetEBPFSource) Name() string            { return netEBPFSourceName }
func (s *NetEBPFSource) Interval() time.Duration { return s.Every }
func (s *NetEBPFSource) Timeout() time.Duration  { return s.Deadline }

func (s *NetEBPFSource) ensureInit() {
	s.initOnce.Do(func() {
		if runtime.GOARCH != "arm64" {
			// read_arg() in mem_net.bpf.c walks the arm64 pt_regs layout to
			// fetch tcp_sendmsg's size argument. On another arch that read
			// would return a plausible-looking wrong number.
			s.initErr = fmt.Errorf(
				"net-ebpf requires linux/arm64 (running linux/%s); the tcp_sendmsg size argument is decoded with the arm64 pt_regs layout",
				runtime.GOARCH)
			return
		}
		spec, err := loadNetCollectionSpec()
		if err != nil {
			s.initErr = err
			return
		}
		if symbols := readNet_KernelSymbols(netKallsymsPath); symbols != nil {
			for _, probe := range netProbes {
				if reason := netProbeSymbolFailure(probe.Symbol, symbols); reason != "" {
					s.failures[probe.ID] = reason
				}
			}
		}
		prepareNetCollectionSpec(spec, s.failures)
		if err := rlimit.RemoveMemlock(); err != nil {
			// Not fatal: hardened hosts may pre-set memlock. The load below
			// reports EPERM if the limit is actually insufficient.
		}
		collection, err := ebpf.NewCollection(spec)
		if err != nil {
			s.initErr = fmt.Errorf("load mem_net BPF collection: %w", err)
			return
		}
		pidsMap, ok := collection.Maps["target_pids"]
		if !ok {
			collection.Close() // no error to handle: ebpf.Collection.Close() returns nothing
			s.initErr = fmt.Errorf("mem_net BPF map target_pids not found")
			return
		}
		for _, pid := range s.PIDs {
			if pid <= 0 {
				continue
			}
			if err := pidsMap.Update(uint32(pid), uint8(1), ebpf.UpdateAny); err != nil {
				collection.Close()
				s.initErr = fmt.Errorf("register target pid %d in mem_net BPF map: %w", pid, err)
				return
			}
		}
		// cfg/enabled is deliberately NOT written here. mem_net's cfg gates
		// the memory helper paths; nothing on the network side reads it, and
		// both sources share one object, so writing it from two independent
		// loaders would be an unnecessary cross-track dependency.
		for _, probe := range netProbes {
			if s.failures[probe.ID] != "" {
				continue
			}
			program := collection.Programs[probe.Program]
			if program == nil {
				s.failures[probe.ID] = "compiled kprobe program missing"
				continue
			}
			kprobeLink, err := link.Kprobe(probe.Symbol, program, nil)
			if err != nil {
				s.failures[probe.ID] = "kprobe_attach_failed: " + err.Error()
				continue
			}
			s.links = append(s.links, kprobeLink)
			s.attached[probe.ID] = true
		}
		s.collection = collection
	})
}

// Close detaches the network probes. It is idempotent and safe after a failed
// initialization. Each source owns its collection, so closing this source
// never touches the memory track's probes on the same object.
func (s *NetEBPFSource) Close() error {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var firstErr error
	for _, kprobeLink := range s.links {
		if err := kprobeLink.Close(); err != nil && firstErr == nil {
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

// Collect drains the agg map for the network groups. Every counter is
// cumulative; callers derive rates exactly like other cann.metrics.v1 series.
func (s *NetEBPFSource) Collect(ctx context.Context) ([]Point, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	s.ensureInit()
	if s.initErr != nil {
		return s.unavailablePoints(s.initErr.Error()), []string{"net-ebpf: " + s.initErr.Error()}, nil
	}
	collection := s.collection
	if collection == nil {
		return s.unavailablePoints("mem_net BPF collection is nil"), []string{"net-ebpf: BPF collection is nil"}, nil
	}
	aggMap, ok := collection.Maps["agg"]
	if !ok {
		return s.unavailablePoints("mem_net BPF map agg missing"), []string{"net-ebpf: BPF map agg missing"}, nil
	}
	samples, err := readNetAgg(aggMap)
	if err != nil {
		return s.statusPoints(), []string{"net-ebpf: read agg: " + err.Error()}, nil
	}
	points := s.trafficPoints(samples)
	points = append(points, s.statusPoints()...)
	var warnings []string
	if s.attachedProbeCount() == 0 {
		warnings = append(warnings,
			"net-ebpf: no network probe attached; npu_tcp_* and npu_dev_xmit_ops_total are unavailable, not zero")
	}
	if s.failureSummary() != "" {
		warnings = append(warnings, "net-ebpf: "+s.failureSummary())
	}
	// Probe-flow accounting is the shared memnet_stats array, indexed by
	// group. agg_drops is a real loss signal (map full or insert failure), so
	// it is reported as a warning rather than folded into a metric.
	for _, stat := range readNetStats(collection) {
		if stat.AggDrops > 0 {
			warnings = append(warnings, fmt.Sprintf(
				"net-ebpf: mem_net agg_drops=%d for network groups %s; counts below may under-report",
				stat.AggDrops, stat.Groups))
		}
		// For the retransmit group, missing_inflight counts events that fired
		// from the retransmit timer in softirq context (tgid 0) and therefore
		// could not be attributed to the target. Counting them is what keeps
		// npu_tcp_retrans_total from silently reporting a lower bound as if it
		// were the whole truth.
		if stat.Groups == strconv.FormatUint(uint64(netGroupTCPRetrans), 10) && stat.MissingInflight > 0 {
			warnings = append(warnings, fmt.Sprintf(
				"net-ebpf: %d retransmit/loss events ran in softirq context and could not be attributed to the target; npu_tcp_retrans_total and npu_tcp_loss_total are lower bounds",
				stat.MissingInflight))
		}
	}
	return points, warnings, nil
}

func loadNetCollectionSpec() (*ebpf.CollectionSpec, error) {
	if len(netBPFObject) == 0 {
		return nil, fmt.Errorf("net-ebpf: embedded BPF object is empty (build internal/metrics/bpf/mem_net.bpf.c)")
	}
	spec, err := ebpf.LoadCollectionSpecFromReader(bytes.NewReader(netBPFObject))
	if err != nil {
		return nil, fmt.Errorf("net-ebpf: parse embedded BPF object: %w", err)
	}
	return spec, nil
}

func netProbeSymbols() map[string]struct{} {
	wanted := make(map[string]struct{}, len(netProbes))
	for _, probe := range netProbes {
		wanted[probe.Symbol] = struct{}{}
	}
	return wanted
}

// readNet_KernelSymbols inventories only the network symbols. A nil result
// means /proc/kallsyms was unreadable: every probe is then attempted and the
// explicit link.Kprobe call reports the real error.
func readNet_KernelSymbols(path string) map[string]netSymbol {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parseNetKernelSymbols(data, netProbeSymbols())
}

// parseNetKernelSymbols keeps the same duplicate/module tracking as the driver
// parser but is a separate function, so the network track can grow its own
// rules without touching the driver layer.
func parseNetKernelSymbols(data []byte, wanted map[string]struct{}) map[string]netSymbol {
	out := make(map[string]netSymbol, len(wanted))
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
		entry := out[name]
		entry.Count++
		duplicate := false
		for _, existing := range entry.Modules {
			if existing == module {
				duplicate = true
				break
			}
		}
		if !duplicate {
			entry.Modules = append(entry.Modules, module)
			sort.Strings(entry.Modules)
		}
		out[name] = entry
	}
	return out
}

func netProbeSymbolFailure(symbol string, symbols map[string]netSymbol) string {
	entry, ok := symbols[symbol]
	if !ok || entry.Count == 0 {
		return "symbol_not_found: no t/T entry for " + symbol + " in " + netKallsymsPath
	}
	if entry.Count == 1 {
		return ""
	}
	modules := append([]string(nil), entry.Modules...)
	if len(modules) == 0 {
		modules = []string{"unknown"}
	}
	return fmt.Sprintf("ambiguous_kernel_symbol: %s has %d function entries in modules %s; skipped",
		symbol, entry.Count, strings.Join(modules, ","))
}

// prepareNetCollectionSpec clears kprobe AttachTo fields and removes programs
// whose symbol is missing or ambiguous.
//
// cilium/ebpf resolves every non-empty kprobe AttachTo while loading the
// collection, and one failure rejects the whole object. The network track must
// never take down the memory track's programs just because one TCP symbol is
// unavailable on this kernel.
func prepareNetCollectionSpec(spec *ebpf.CollectionSpec, failures map[int]string) {
	if spec == nil {
		return
	}
	for _, program := range spec.Programs {
		if strings.HasPrefix(program.SectionName, "kprobe/") || strings.HasPrefix(program.SectionName, "kretprobe/") {
			program.AttachTo = ""
		}
	}
	for _, probe := range netProbes {
		if failures[probe.ID] == "" {
			continue
		}
		delete(spec.Programs, probe.Program)
	}
}

// readNetAgg returns only the rows the network track owns.
func readNetAgg(m *ebpf.Map) ([]netAggSample, error) {
	var out []netAggSample
	var key netAggKey
	var value netAggValue
	iterator := m.Iterate()
	for iterator.Next(&key, &value) {
		if !isNetGroup(key.Group) {
			continue
		}
		if value.Count == 0 && value.Bytes == 0 {
			continue
		}
		out = append(out, netAggSample{Key: key, Value: value})
	}
	if err := iterator.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func isNetGroup(group uint32) bool {
	switch group {
	case netGroupTCPSend, netGroupTCPRecv, netGroupTCPRetrans, netGroupTCPConn, netGroupDevXmit:
		return true
	default:
		return false
	}
}

// netStatSample aggregates the per-group stats slots this source's probes use.
type netStatsRef struct {
	Groups string
	netStatSample
}

func readNetStats(collection *ebpf.Collection) []netStatsRef {
	m, ok := collection.Maps["stats"]
	if !ok {
		return nil
	}
	seen := make(map[uint32]struct{})
	var out []netStatsRef
	for _, probe := range netProbes {
		if _, done := seen[probe.Group]; done {
			continue
		}
		seen[probe.Group] = struct{}{}
		var value netStatSample
		if err := m.Lookup(probe.Group, &value); err != nil {
			continue
		}
		if value == (netStatSample{}) {
			continue
		}
		out = append(out, netStatsRef{Groups: strconv.FormatUint(uint64(probe.Group), 10), netStatSample: value})
	}
	return out
}

// netMetricSpec ties one requested metric to the probe group that feeds it.
// It is the authority for "which attach failure makes this metric
// unavailable", so it must cover netRequestedMetrics exactly.
type netMetricSpec struct {
	Name  string
	Group uint32
}

var netMetricSpecs = []netMetricSpec{
	{"npu_tcp_send_ops_total", netGroupTCPSend},
	{"npu_tcp_send_bytes_total", netGroupTCPSend},
	{"npu_tcp_send_size_bytes", netGroupTCPSend},
	{"npu_tcp_recv_ops_total", netGroupTCPRecv},
	{"npu_tcp_retrans_total", netGroupTCPRetrans},
	{"npu_tcp_loss_total", netGroupTCPRetrans},
	{"npu_tcp_retrans_ratio", netGroupTCPRetrans},
	{"npu_dev_xmit_ops_total", netGroupDevXmit},
}

// netRequestedGroups is the set of groups that must all be attached for the
// source status to be "available".
func netRequestedGroups() map[uint32]struct{} {
	out := make(map[uint32]struct{}, len(netMetricSpecs))
	for _, spec := range netMetricSpecs {
		out[spec.Group] = struct{}{}
	}
	return out
}

func (s *NetEBPFSource) groupAttached(group uint32) bool {
	for _, probe := range netProbes {
		if probe.Group == group && s.attached[probe.ID] {
			return true
		}
	}
	return false
}

func (s *NetEBPFSource) attachedProbeCount() int {
	count := 0
	for _, probe := range netProbes {
		if s.attached[probe.ID] {
			count++
		}
	}
	return count
}

func (s *NetEBPFSource) failedProbeCount() int {
	count := 0
	for _, probe := range netProbes {
		if s.failures[probe.ID] != "" {
			count++
		}
	}
	return count
}

func (s *NetEBPFSource) failureSummary() string {
	var parts []string
	for _, probe := range netProbes {
		if reason := s.failures[probe.ID]; reason != "" {
			parts = append(parts, probe.Symbol+": "+reason)
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "; ")
}

func (s *NetEBPFSource) groupFailureReason(group uint32) string {
	var reasons []string
	for _, probe := range netProbes {
		if probe.Group != group || s.attached[probe.ID] {
			continue
		}
		reason := s.failures[probe.ID]
		if reason == "" {
			reason = "probe_not_attached"
		}
		reasons = append(reasons, probe.Symbol+": "+reason)
	}
	if len(reasons) == 0 {
		return "no_probe_for_metric"
	}
	sort.Strings(reasons)
	return strings.Join(reasons, "; ")
}

// netSenderTotals is the per-process send total used as the ratio
// denominator. It is the same value npu_tcp_send_ops_total publishes, which
// keeps npu_tcp_retrans_ratio = retrans / (retrans + send_ops) consistent with
// the counters a dashboard already plots.
func (s *NetEBPFSource) senderTotals(samples []netAggSample) map[netDevTGID]uint64 {
	out := make(map[netDevTGID]uint64)
	for _, sample := range samples {
		if sample.Key.Group != netGroupTCPSend {
			continue
		}
		id := netDevTGID{TGID: sample.Key.TGID, Dev: sample.Key.Dev}
		out[id] += sample.Value.Count
	}
	// The baseline is not rebased: publish() already keeps the exported send
	// counter non-decreasing, and this map is the value the ratio must divide
	// by. Rebasing here would make the ratio lurch on a process restart; the
	// gap in the ratio series is the honest signal instead.
	for id, total := range out {
		s.sendBaseline[id] = total
	}
	return out
}

// publish keeps a counter non-decreasing from the consumer's point of view.
//
// agg is keyed by tgid and never deleted by BPF, so after a target restart the
// fresh key starts at zero while the old row lingers. Exports carry an offset
// so the counter can only grow; a decrease would be read as a reset and would
// under-report for the whole following window.
//
// The offset must persist across subsequent samples (raw 2 then raw 5 after a
// peak of 25 publishes 27 then 30), so the comparison is made against the
// PUBLISHED value, not the last raw one. Comparing to the raw value would drop
// the offset as soon as raw climbed past it, and the exported counter would
// jump backwards.
func (s *NetEBPFSource) publish(identity string, raw uint64) uint64 {
	offset := s.lastPublished[identity+"|offset"]
	published := offset + raw
	if previous := s.lastPublished[identity]; published < previous {
		// The raw counter went backwards: fold the previous published value
		// into the offset so this and every later sample stay >= it.
		offset = previous
		published = offset + raw
	}
	s.lastPublished[identity+"|offset"] = offset
	s.lastPublished[identity] = published
	return published
}

func (s *NetEBPFSource) processLabel(tgid uint32) string {
	return "pid:" + strconv.FormatUint(uint64(tgid), 10)
}

// sanitizeNetComm lives in net_ebpf_ratio.go: it is pure label hygiene and is
// unit-tested on every platform.

func (s *NetEBPFSource) commFor(tgid uint32) string {
	root := s.ProcRoot
	if root == "" {
		return ""
	}
	data, err := os.ReadFile(root + "/" + strconv.FormatUint(uint64(tgid), 10) + "/comm")
	if err != nil {
		return ""
	}
	return sanitizeNetComm(string(data))
}

// trafficPoints converts agg rows into the requested metric set.
//
// Label policy (low cardinality on purpose):
//   - the primary per-process counter series (send ops/bytes, recv ops) carry
//     pid (tgid) and comm;
//   - retransmit, loss, xmit and the derived ratio carry only the process
//     group, because they are host-level statements and a comm label would
//     multiply series without adding diagnosis.
func (s *NetEBPFSource) trafficPoints(samples []netAggSample) []Point {
	points := make([]Point, 0, len(samples)*2+len(netMetricSpecs))
	senderTotals := s.senderTotals(samples)

	retrans := make(map[netDevTGID]uint64)
	loss := make(map[netDevTGID]uint64)
	recvOps := make(map[netDevTGID]uint64)
	sendBytes := make(map[netDevTGID]uint64)
	xmit := make(map[netDevTGID]uint64)
	sendSize := make(map[netDevTGID]netAggValue)

	for _, sample := range samples {
		id := netDevTGID{TGID: sample.Key.TGID, Dev: sample.Key.Dev}
		switch sample.Key.Group {
		case netGroupTCPSend:
			sendBytes[id] += sample.Value.Bytes
			// add_agg() counts once per call and accumulates tcp_sendmsg's
			// size argument in agg.bytes, so one agg row is one size
			// observation. (size_hist belongs to the u/kprobe latency path;
			// the network probes write agg only, so the histogram is built
			// here.) Map values are not addressable, so mutate a local copy.
			accumulated := sendSize[id]
			accumulated.Count += sample.Value.Count
			accumulated.Bytes += sample.Value.Bytes
			sendSize[id] = accumulated
		case netGroupTCPRecv:
			recvOps[id] += sample.Value.Count
		case netGroupTCPRetrans:
			if sample.Key.Sub == netRetransSubLoss {
				loss[id] += sample.Value.Count
			} else {
				// Any other sub in group 22 is tcp_retransmit_skb. Unknown subs
				// are folded into retransmissions rather than dropped: a
				// vanishing retransmit count is worse than an over-count.
				retrans[id] += sample.Value.Count
			}
		case netGroupDevXmit:
			xmit[id] += sample.Value.Count
		}
	}

	for _, id := range sortedNetDevTGIDs(senderTotals) {
		comm := s.commFor(id.TGID)
		primary := s.primaryLabels(id.TGID, comm)
		points = append(points,
			netPoint(Counter("npu_tcp_send_ops_total", "count",
				float64(s.publish(netSeriesIdentity("send_ops", id), senderTotals[id])), primary)),
			netPoint(Counter("npu_tcp_send_bytes_total", "bytes",
				float64(s.publish(netSeriesIdentity("send_bytes", id), sendBytes[id])), primary)),
		)
	}
	for _, id := range sortedNetDevTGIDs(recvOps) {
		points = append(points, netPoint(Counter("npu_tcp_recv_ops_total", "count",
			float64(s.publish(netSeriesIdentity("recv_ops", id), recvOps[id])),
			s.primaryLabels(id.TGID, s.commFor(id.TGID)))))
	}
	for _, id := range sortedNetDevTGIDs(retrans) {
		points = append(points, netPoint(Counter("npu_tcp_retrans_total", "count",
			float64(s.publish(netSeriesIdentity("retrans", id), retrans[id])),
			s.handleLabels(id.TGID))))
	}
	for _, id := range sortedNetDevTGIDs(loss) {
		points = append(points, netPoint(Counter("npu_tcp_loss_total", "count",
			float64(s.publish(netSeriesIdentity("loss", id), loss[id])),
			s.handleLabels(id.TGID))))
	}
	for _, id := range sortedNetDevTGIDs(xmit) {
		points = append(points, netPoint(Counter("npu_dev_xmit_ops_total", "count",
			float64(s.publish(netSeriesIdentity("xmit", id), xmit[id])),
			s.handleLabels(id.TGID))))
	}

	// Send size histogram, one series per process.
	sizeIDs := make([]netDevTGID, 0, len(sendSize))
	for id := range sendSize {
		sizeIDs = append(sizeIDs, id)
	}
	sort.Slice(sizeIDs, func(i, j int) bool {
		if sizeIDs[i].TGID != sizeIDs[j].TGID {
			return sizeIDs[i].TGID < sizeIDs[j].TGID
		}
		return sizeIDs[i].Dev < sizeIDs[j].Dev
	})
	for _, id := range sizeIDs {
		value := sendSize[id]
		if value.Bytes == 0 {
			// A zero-byte tcp_sendmsg cannot be placed in a bucket; putting it
			// in bucket 0 would invent "sends of <=64B" that never happened.
			continue
		}
		hist := netSendSizeHistogram(value)
		points = append(points, netPoint(HistogramPoint("npu_tcp_send_size_bytes", "bytes", hist,
			s.primaryLabels(id.TGID, s.commFor(id.TGID)))))
	}

	// Process-scoped retransmit ratio. The denominator is the process's own
	// send total plus its retransmissions; when both are zero the point is
	// OMITTED (see netRetransRatioPoint).
	for _, id := range sortedNetDevTGIDs(retrans) {
		if point, ok := netRetransRatioPoint(retrans[id], senderTotals[id], s.processGroup(id.TGID)); ok {
			points = append(points, point)
		}
	}
	return points
}

func netSeriesIdentity(kind string, id netDevTGID) string {
	return kind + ":" + strconv.FormatUint(uint64(id.TGID), 10) + ":" + strconv.FormatUint(uint64(id.Dev), 10)
}

func sortedNetDevTGIDs(rows map[netDevTGID]uint64) []netDevTGID {
	ids := make([]netDevTGID, 0, len(rows))
	for id := range rows {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if ids[i].TGID != ids[j].TGID {
			return ids[i].TGID < ids[j].TGID
		}
		return ids[i].Dev < ids[j].Dev
	})
	return ids
}

func (s *NetEBPFSource) primaryLabels(tgid uint32, comm string) map[string]string {
	labels := map[string]string{
		"pid":        s.processLabel(tgid),
		"confidence": "probe",
		"device":     "host",
	}
	if comm != "" {
		labels["comm"] = comm
	}
	return labels
}

func (s *NetEBPFSource) handleLabels(tgid uint32) map[string]string {
	return map[string]string{
		"process":    s.processGroup(tgid),
		"confidence": "probe",
		"device":     "host",
	}
}

func (s *NetEBPFSource) processGroup(tgid uint32) string {
	return "tgid:" + strconv.FormatUint(uint64(tgid), 10)
}

// netSendSizeHistogram builds the schema histogram for one agg row. The
// bucketing itself lives in netSendSizeBuckets (net_ebpf_ratio.go) so it is
// unit-tested on every platform; this wrapper only binds the shared ladder.
func netSendSizeHistogram(value netAggValue) Histogram {
	return netSendSizeBuckets(value.Count, value.Bytes)
}

// netRetransRatioPoint lives in net_ebpf_ratio.go because it is pure logic
// shared with the Windows-buildable tests.

func netPoint(point Point) Point {
	point.Source = netEBPFSourceName
	if point.Device == "" && point.Labels != nil {
		point.Device = point.Labels["device"]
	}
	return point
}

// statusPoints mirrors the driver source's statusPoints/unavailablePoints pair:
// one source-level gauge plus one status gauge per requested metric, so a
// dormant-but-attached probe is distinguishable from a failed attach.
func (s *NetEBPFSource) statusPoints() []Point {
	attached := s.attachedProbeCount()
	failed := s.failedProbeCount()
	missingGroups := 0
	for group := range netRequestedGroups() {
		if !s.groupAttached(group) {
			missingGroups++
		}
	}
	status := "available"
	switch {
	case attached == 0:
		status = "unavailable"
	case failed > 0 || missingGroups > 0:
		status = "degraded"
	}
	infoLabels := map[string]string{
		"status":          status,
		"probes_attached": strconv.Itoa(attached),
		"probes_failed":   strconv.Itoa(failed),
		"arch":            runtime.GOARCH,
		"device":          "host",
		"confidence":      "probe",
		// Zero send/recv/xmit counters are the normal idle state, but a zero
		// retransmit counter is NOT evidence of no retransmits: those run in
		// softirq and cannot be attributed to the target process. Both facts
		// are stated so neither can be read as "measured, and fine".
		"note": "send/recv/xmit are process-scoped; retransmit/loss are softirq-scoped and report unavailable",
	}
	if failure := s.failureSummary(); failure != "" {
		infoLabels["reason"] = failure
	}
	points := []Point{netPoint(Gauge("npu_net_source_info", "count", 1, infoLabels))}

	for _, spec := range netMetricSpecs {
		metricStatus, reason := netMetricStatus(spec.Name, spec.Group,
			s.groupAttached(spec.Group), s.groupFailureReason(spec.Group))
		points = append(points, netPoint(Gauge("npu_net_metric_status", "count", 1, map[string]string{
			"metric": spec.Name, "status": metricStatus, "reason": reason,
			"device": "host", "confidence": "probe",
		})))
	}
	return points
}

// unavailablePoints is used when the object itself could not be loaded. Every
// requested metric is then unavailable with the load error as its reason.
func (s *NetEBPFSource) unavailablePoints(reason string) []Point {
	points := []Point{netPoint(Gauge("npu_net_source_info", "count", 1, map[string]string{
		"status": "unavailable", "reason": reason, "arch": runtime.GOARCH,
		"probes_attached": "0", "probes_failed": strconv.Itoa(len(netProbes)),
		"device": "host", "confidence": "probe",
		"note": "single-node: zero counters mean no off-host traffic, not a fault",
	}))}
	for _, name := range netRequestedMetrics {
		points = append(points, netPoint(Gauge("npu_net_metric_status", "count", 1, map[string]string{
			"metric": name, "status": "unavailable", "reason": reason,
			"device": "host", "confidence": "probe",
		})))
	}
	return points
}
