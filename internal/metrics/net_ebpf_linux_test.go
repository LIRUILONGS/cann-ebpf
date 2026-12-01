//go:build linux

package metrics

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// These tests exercise the linux-only BPF-side symbols of the network track.
// The platform-independent reduction (ratio, bucket ladder, labels, stub
// availability) is covered by net_ebpf_test.go so it also runs on Windows;
// this file is split apart only because netAggValue, the agg mirrors and the
// loader do not exist in the non-linux build.

func TestNetAggStructsMatchBPFLayout(t *testing.T) {
	// struct agg_key is four __u32; struct agg_value is two __u64. A drift here
	// would silently mismatch the map value size and every read would fail or
	// return garbage.
	if got := unsafe.Sizeof(netAggKey{}); got != 16 {
		t.Fatalf("sizeof(struct agg_key)=%d want 16", got)
	}
	if got := unsafe.Sizeof(netAggValue{}); got != 16 {
		t.Fatalf("sizeof(struct agg_value)=%d want 16", got)
	}
	if got := unsafe.Sizeof(netStatSample{}); got != 40 {
		t.Fatalf("sizeof(netStatSample)=%d want 40 (5 x __u64 prefix of struct memnet_stats)", got)
	}
	if got := netHistBuckets; got != 24 {
		t.Fatalf("MEMNET_HIST_BUCKETS=%d want 24", got)
	}
}

func TestNetSendSizeHistogramFromAggRow(t *testing.T) {
	// One tcp_sendmsg of 300 bytes: exactly one observation, in the bucket the
	// C size_bucket() would choose.
	hist := netSendSizeHistogram(netAggValue{Count: 1, Bytes: 300})
	if hist.Cumulative {
		t.Fatal("size histogram must not be cumulative")
	}
	if hist.Count != 1 || hist.Sum != 300 {
		t.Fatalf("count=%d sum=%v want 1/300", hist.Count, hist.Sum)
	}
	if hist.Counts[netSizeBucketIndex(300)] != 1 {
		t.Fatalf("counts=%v want a single observation in bucket %d", hist.Counts, netSizeBucketIndex(300))
	}
	// The shared ladder and the linux-facing bound list must be identical.
	if len(netHistogramBounds) != netHistBuckets {
		t.Fatalf("netHistogramBounds len=%d want %d", len(netHistogramBounds), netHistBuckets)
	}
	for i := range netHistogramBounds {
		if netHistogramBounds[i] != netSizeHistogramBounds()[i] {
			t.Fatalf("bound %d: linux list=%v shared list=%v", i, netHistogramBounds[i], netSizeHistogramBounds()[i])
		}
	}
}

func TestNetProbesCoverEveryRequestedGroup(t *testing.T) {
	programs := make(map[string]bool, len(netProbes))
	for _, probe := range netProbes {
		if programs[probe.Program] {
			t.Fatalf("duplicate program %s", probe.Program)
		}
		programs[probe.Program] = true
		if !isNetGroup(probe.Group) {
			t.Fatalf("probe %s uses group %d which readNetAgg filters out", probe.Symbol, probe.Group)
		}
	}
	// Every requested group must have at least one probe, otherwise its metric
	// could never be anything but unavailable.
	for group := range netRequestedGroups() {
		found := false
		for _, probe := range netProbes {
			if probe.Group == group {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("metric group %d has no compiled probe", group)
		}
	}
	// Group 22 must carry both subs, or retransmit and loss would collapse.
	subs := map[uint32]bool{}
	for _, probe := range netProbes {
		if probe.Group == netGroupTCPRetrans {
			subs[probe.Sub] = true
		}
	}
	if !subs[netRetransSubRetrans] || !subs[netRetransSubLoss] {
		t.Fatalf("group 22 subs=%v want both 0 and 1", subs)
	}
}

func TestNetParseKernelSymbolsTracksDuplicates(t *testing.T) {
	data := []byte(
		"ffffffff81000000 T tcp_sendmsg\n" +
			"ffffffff81000100 T tcp_recvmsg\n" +
			"ffffffffc0100000 t tcp_retransmit_skb\t[sunrpc]\n" +
			"ffffffffc0200000 t tcp_retransmit_skb\t[other]\n" +
			"ffffffff81000200 T unrelated_symbol\n")
	symbols := parseNetKernelSymbols(data, netProbeSymbols())
	if got := symbols["tcp_sendmsg"].Count; got != 1 {
		t.Fatalf("tcp_sendmsg count=%d want 1", got)
	}
	if got := netProbeSymbolFailure("tcp_sendmsg", symbols); got != "" {
		t.Fatalf("unique symbol reported failure %q", got)
	}
	duplicate := symbols["tcp_retransmit_skb"]
	if duplicate.Count != 2 {
		t.Fatalf("tcp_retransmit_skb count=%d want 2", duplicate.Count)
	}
	if reason := netProbeSymbolFailure("tcp_retransmit_skb", symbols); reason == "" {
		t.Fatal("ambiguous symbol must be rejected")
	}
	if reason := netProbeSymbolFailure("dev_queue_xmit", symbols); reason == "" {
		t.Fatal("missing symbol must be rejected")
	}
	if _, ok := symbols["unrelated_symbol"]; ok {
		t.Fatal("unrelated symbol should be ignored")
	}
}

func TestNetPrepareCollectionSpecPrunesFailedPrograms(t *testing.T) {
	spec, err := loadNetCollectionSpec()
	if err != nil {
		t.Fatal(err)
	}
	// The Go probe table must name programs that actually exist in the object.
	for _, probe := range netProbes {
		if spec.Programs[probe.Program] == nil {
			t.Fatalf("BPF object missing program %s (%s)", probe.Program, probe.Symbol)
		}
	}
	failures := map[int]string{3: "ambiguous_kernel_symbol: tcp_retransmit_skb", 5: "symbol_not_found: dev_queue_xmit"}
	prepareNetCollectionSpec(spec, failures)
	if spec.Programs["on_tcp_retransmit"] != nil || spec.Programs["on_dev_queue_xmit"] != nil {
		t.Fatal("failed network programs were not pruned")
	}
	if spec.Programs["on_tcp_sendmsg"] == nil || spec.Programs["on_tcp_enter_loss"] == nil {
		t.Fatal("healthy network programs must survive pruning")
	}
	// Pruning one track's programs must not remove the other track's programs:
	// both loaders share this object.
	if spec.Programs["on_tcp_enter_loss"] == nil {
		t.Fatal("group 22 sibling probe was pruned with its ambiguous partner")
	}
	for name, program := range spec.Programs {
		if isNetKprobeSection(program.SectionName) && program.AttachTo != "" {
			t.Fatalf("%s still has kprobe AttachTo=%q", name, program.AttachTo)
		}
	}
}

func isNetKprobeSection(section string) bool {
	return len(section) > 6 && (section[:6] == "kprobe" || section[:6] == "kretpr")
} // The status gauges are the availability contract: an attached-but-dormant
// probe must read "available", a failed group must read "unavailable" with its
// own reason, and the source must degrade rather than lie.
func TestNetStatusDistinguishesDormantFromFailed(t *testing.T) {
	source := NewNetEBPFSource([]int{123}, 1e9, 1e9)
	source.initOnce.Do(func() {}) // do not touch the real kernel
	source.attached = map[int]bool{1: true, 3: true, 4: true}
	source.failures = map[int]string{5: "symbol_not_found: dev_queue_xmit"}

	points := source.statusPoints()
	var sourceStatus string
	metricStatus := map[string]string{}
	metricReason := map[string]string{}
	for _, point := range points {
		switch point.Name {
		case "npu_net_source_info":
			sourceStatus = point.Labels["status"]
			if point.Labels["probes_attached"] != fmt.Sprint(len(source.attached)) {
				t.Fatalf("probes_attached=%q", point.Labels["probes_attached"])
			}
		case "npu_net_metric_status":
			metricStatus[point.Labels["metric"]] = point.Labels["status"]
			metricReason[point.Labels["metric"]] = point.Labels["reason"]
		}
	}
	if sourceStatus != "degraded" {
		t.Fatalf("source status=%q want degraded (recv and xmit are down)", sourceStatus)
	}
	// Attached groups stay available even with zero traffic: this is the whole
	// point of the status gauge for the process-context probes.
	for _, name := range []string{"npu_tcp_send_ops_total"} {
		if metricStatus[name] != "available" {
			t.Fatalf("%s status=%q want available (dormant, not failed)", name, metricStatus[name])
		}
	}
	// Retransmit/loss are available, but only partly covered: the retransmit
	// timer runs in softirq (tgid 0) while the sender's synchronous retransmit
	// runs in the workload's own context. Measured on the reference host over
	// 30s: 21 calls, 4 attributable to orinfer, 16 at tgid 0. The status must
	// say available AND carry the lower-bound caveat, otherwise the reader
	// treats a partial count as complete.
	for _, name := range []string{"npu_tcp_retrans_total", "npu_tcp_loss_total"} {
		if metricStatus[name] != "available" {
			t.Fatalf("%s status=%q want available (synchronous half is attributable)",
				name, metricStatus[name])
		}
		if !strings.Contains(metricReason[name], "partial_coverage") {
			t.Fatalf("%s reason=%q want partial_coverage", name, metricReason[name])
		}
	}
	if metricStatus["npu_dev_xmit_ops_total"] != "unavailable" {
		t.Fatalf("xmit status=%q want unavailable", metricStatus["npu_dev_xmit_ops_total"])
	}
	if metricReason["npu_dev_xmit_ops_total"] == "" {
		t.Fatal("unavailable metric must carry a reason")
	}
	// The ratio is derived from the retransmit counters, so it carries both the
	// zero-denominator rule and the lower-bound caveat of its numerator.
	if !strings.Contains(metricReason["npu_tcp_retrans_ratio"], "omitted_when_denominator_zero") {
		t.Fatalf("ratio reason=%q want the denominator rule", metricReason["npu_tcp_retrans_ratio"])
	}
	if !strings.Contains(metricReason["npu_tcp_retrans_ratio"], "lower bound") {
		t.Fatalf("ratio reason=%q must carry the lower-bound caveat",
			metricReason["npu_tcp_retrans_ratio"])
	}
	for _, point := range points {
		if point.Validate() != nil {
			continue
		}
		if point.Source != netEBPFSourceName {
			t.Fatalf("status point %s source=%q", point.Name, point.Source)
		}
	}
}

func TestNetStatusUnavailableWhenNothingAttached(t *testing.T) {
	source := NewNetEBPFSource(nil, 1e9, 1e9)
	source.initOnce.Do(func() {})
	source.attached = map[int]bool{}
	source.failures = map[int]string{1: "kprobe_attach_failed: EPERM"}
	points := source.statusPoints()
	for _, point := range points {
		if point.Name == "npu_net_source_info" {
			if point.Labels["status"] != "unavailable" {
				t.Fatalf("status=%q want unavailable", point.Labels["status"])
			}
			return
		}
	}
	t.Fatal("npu_net_source_info missing")
}

func TestNetUnavailablePointsCoverCatalog(t *testing.T) {
	source := NewNetEBPFSource(nil, 1e9, 1e9)
	points := source.unavailablePoints("load mem_net BPF collection: operation not permitted")
	if len(points) != len(netRequestedMetrics)+1 {
		t.Fatalf("points=%d want %d", len(points), len(netRequestedMetrics)+1)
	}
	seen := map[string]bool{}
	for _, point := range points {
		if point.Name == "npu_net_metric_status" {
			seen[point.Labels["metric"]] = true
			if point.Labels["status"] != "unavailable" {
				t.Fatalf("metric %s status=%q", point.Labels["metric"], point.Labels["status"])
			}
		}
	}
	for _, name := range netRequestedMetrics {
		if !seen[name] {
			t.Fatalf("missing unavailable status for %s", name)
		}
	}
}

func TestNetAggValueSize(t *testing.T) {
	// Guard the C/Go ABI the same way the aggregate reads do.
	if unsafe.Sizeof(netAggValue{}) != unsafe.Sizeof(netAggKey{}) {
		t.Fatalf("agg key/value size mismatch: %d vs %d",
			unsafe.Sizeof(netAggKey{}), unsafe.Sizeof(netAggValue{}))
	}
}

// A restarted target process re-creates its agg row at zero. Exports must not
// go backwards, otherwise every rate consumer reads a reset and under-reports
// for the following window.
func TestNetPublishNeverDecreases(t *testing.T) {
	s := NewNetEBPFSource(nil, time.Second, time.Second)
	identity := netSeriesIdentity("send_ops", netDevTGID{TGID: 42, Dev: 0xffffffff})
	if got := s.publish(identity, 10); got != 10 {
		t.Fatalf("first publish=%d want 10", got)
	}
	if got := s.publish(identity, 25); got != 25 {
		t.Fatalf("second publish=%d want 25", got)
	}
	got := s.publish(identity, 2)
	if got < 25 {
		t.Fatalf("publish after reset=%d decreased below 25", got)
	}
	if got != 27 {
		t.Fatalf("publish after reset=%d want 27 (offset 25 + 2)", got)
	}
	if got := s.publish(identity, 5); got != 30 {
		t.Fatalf("publish=%d want 30", got)
	}
}

func TestNetMetricSpecsCoverTheCatalog(t *testing.T) {
	if len(netMetricSpecs) != len(netRequestedMetrics) {
		t.Fatalf("metric specs=%d catalog=%d", len(netMetricSpecs), len(netRequestedMetrics))
	}
	specs := make(map[string]uint32, len(netMetricSpecs))
	for _, spec := range netMetricSpecs {
		specs[spec.Name] = spec.Group
	}
	for _, name := range netRequestedMetrics {
		if _, ok := specs[name]; !ok {
			t.Fatalf("metric spec missing %s", name)
		}
	}
	// The wiring itself is the contract: a metric must be reported unavailable
	// when its own probe group failed, and no other group.
	want := map[string]uint32{
		"npu_tcp_send_ops_total":   20,
		"npu_tcp_send_bytes_total": 20,
		"npu_tcp_send_size_bytes":  20,
		"npu_tcp_recv_ops_total":   21,
		"npu_tcp_retrans_total":    22,
		"npu_tcp_loss_total":       22,
		"npu_tcp_retrans_ratio":    22,
		"npu_dev_xmit_ops_total":   24,
	}
	for name, group := range want {
		if got := specs[name]; got != group {
			t.Fatalf("%s -> group %d want %d", name, got, group)
		}
	}
}

func TestNetSeriesIdentityIsDistinctPerProcess(t *testing.T) {
	a := netSeriesIdentity("send_ops", netDevTGID{TGID: 1, Dev: 0xffffffff})
	b := netSeriesIdentity("send_ops", netDevTGID{TGID: 2, Dev: 0xffffffff})
	c := netSeriesIdentity("send_bytes", netDevTGID{TGID: 1, Dev: 0xffffffff})
	if a == b || a == c || b == c {
		t.Fatalf("series identities collide: %q %q %q", a, b, c)
	}
	if !strings.Contains(a, strconv.FormatUint(1, 10)) {
		t.Fatalf("identity %q does not name its tgid", a)
	}
}
