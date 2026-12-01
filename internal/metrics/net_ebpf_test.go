package metrics

import (
	"math"
	"sort"
	"strings"
	"testing"
	"time"
)

// These tests are pure functions only: they must pass on Windows, where the
// linux-only BPF source is not compiled. The platform-independent pieces of the
// network reduction (ratio omission, size buckets, label policy, catalog and
// stub availability) therefore live in this file and are shared with the linux
// build. Kernel-facing symbols (netAggValue, netMetricSpecs, publish, the
// loader) are covered by net_ebpf_linux_test.go instead.

func TestNetRequestedMetricCatalogIsTheEmittedSet(t *testing.T) {
	if netEBPFSourceName != "net-ebpf" {
		t.Fatalf("netEBPFSourceName=%q want net-ebpf", netEBPFSourceName)
	}
	want := []string{
		"npu_tcp_send_ops_total",
		"npu_tcp_send_bytes_total",
		"npu_tcp_send_size_bytes",
		"npu_tcp_recv_ops_total",
		"npu_tcp_retrans_total",
		"npu_tcp_loss_total",
		"npu_tcp_retrans_ratio",
		"npu_dev_xmit_ops_total",
	}
	got := NetRequestedMetrics()
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if len(got) != len(sortedWant) {
		t.Fatalf("catalog len=%d want %d", len(got), len(sortedWant))
	}
	for i := range sortedWant {
		if got[i] != sortedWant[i] {
			t.Fatalf("catalog[%d]=%q want %q", i, got[i], sortedWant[i])
		}
	}
}

// The ratio contract is the one thing a dashboard cannot infer: retrans over
// (retrans+send). A zero denominator must OMIT the point, never 0, never NaN.
func TestNetRetransRatioOmitsZeroDenominator(t *testing.T) {
	if _, ok := netRetransRatioPoint(0, 0, "tgid:1"); ok {
		t.Fatal("ratio must be omitted when retrans+send is zero")
	}
	cases := []struct {
		retrans, send uint64
		want          float64
	}{
		{0, 100, 0},
		{5, 95, 0.05},
		{1, 0, 1},
		{50, 50, 0.5},
	}
	for _, tc := range cases {
		point, ok := netRetransRatioPoint(tc.retrans, tc.send, "tgid:7")
		if !ok {
			t.Fatalf("ratio(%d,%d) unexpectedly omitted", tc.retrans, tc.send)
		}
		if point.Name != "npu_tcp_retrans_ratio" || point.Kind != KindGauge {
			t.Fatalf("point=%s/%s want npu_tcp_retrans_ratio/gauge", point.Name, point.Kind)
		}
		if point.Value == nil {
			t.Fatal("ratio gauge has no value")
		}
		if math.IsNaN(*point.Value) || math.IsInf(*point.Value, 0) {
			t.Fatalf("ratio(%d,%d)=%v is not finite", tc.retrans, tc.send, *point.Value)
		}
		if math.Abs(*point.Value-tc.want) > 1e-12 {
			t.Fatalf("ratio(%d,%d)=%v want %v", tc.retrans, tc.send, *point.Value, tc.want)
		}
		if point.Labels["process"] != "tgid:7" {
			t.Fatalf("process label=%q want tgid:7", point.Labels["process"])
		}
		// The ratio is derived, so it must not carry a per-thread or per-comm
		// label: that would multiply series for a host-level statement.
		if _, bad := point.Labels["comm"]; bad {
			t.Fatal("ratio must not carry a comm label")
		}
		if point.Source != netEBPFSourceName {
			t.Fatalf("source=%q want %q", point.Source, netEBPFSourceName)
		}
		if point.Device != "host" {
			t.Fatalf("device=%q want host", point.Device)
		}
	}
}

// NewNetEBPFSource must produce a well-formed source on every platform: the
// name, interval and timeout defaults are what the collector uses to schedule
// it. What the source then reports is platform-specific and is asserted in
// net_ebpf_stub_test.go (!linux) and net_ebpf_linux_test.go (linux).
func TestNetSourceDefaultsArePlatformIndependent(t *testing.T) {
	source := NewNetEBPFSource([]int{123}, 0, 0)
	if source.Name() != netEBPFSourceName {
		t.Fatalf("Name=%q", source.Name())
	}
	if source.Interval() != time.Second || source.Timeout() != 3*time.Second {
		t.Fatalf("defaults interval=%v timeout=%v", source.Interval(), source.Timeout())
	}
	if closer, ok := interface{}(source).(interface{ Close() error }); ok {
		if err := closer.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := closer.Close(); err != nil {
			t.Fatalf("second Close must be a no-op: %v", err)
		}
	}
}

// The size histogram must reproduce size_bucket() from mem_net.bpf.c. These
// boundary values are the ones the C ladder tests, so a drift in either file
// fails here instead of producing a silently wrong distribution.
func TestNetSizeBucketIndexMatchesBPF(size *testing.T) {
	if len(netHistBounds) != 23 {
		size.Fatalf("netHistBounds len=%d want 23 explicit bounds (bucket 23 is overflow)", len(netHistBounds))
	}
	cases := []struct {
		bytes uint64
		want  int
	}{
		{0, 0}, {1, 0}, {64, 0},
		{65, 1}, {128, 1},
		{129, 2}, {256, 2},
		{512, 3}, {513, 4},
		{1024, 4}, {1025, 5},
		{4096, 6},
		{8192, 7}, {8193, 8},
		{16384, 8}, {16385, 9},
		{1048576, 14}, {1048577, 15},
		{1073741824, 22}, {1073741825, 23},
		{1 << 40, 23},
	}
	for _, tc := range cases {
		if got := netSizeBucketIndex(tc.bytes); got != tc.want {
			size.Fatalf("size_bucket(%d)=%d want %d", tc.bytes, got, tc.want)
		}
	}
	// The schema bound list must be exactly the integer ladder plus the
	// overflow bucket, so a change in one table cannot silently drift.
	bounds := netSizeHistogramBounds()
	if len(bounds) != netHistBuckets {
		size.Fatalf("schema bounds=%d want %d", len(bounds), netHistBuckets)
	}
	for i := 1; i < len(bounds); i++ {
		if !(bounds[i] > bounds[i-1]) {
			size.Fatalf("bounds not strictly increasing at %d", i)
		}
	}
	for i, bound := range netHistBounds {
		if bounds[i] != float64(bound) {
			size.Fatalf("bound %d mismatch: schema=%v bpf=%d", i, bounds[i], bound)
		}
	}
	if bounds[len(bounds)-1] <= float64(netHistBounds[len(netHistBounds)-1]) {
		size.Fatal("overflow bucket bound must sit above the last explicit bound")
	}
}

func TestNetSendSizeHistogramIsNonCumulativeAndPlacesTheSample(t *testing.T) {
	hist := netSendSizeBuckets(7, 300)
	if hist.Cumulative {
		t.Fatal("size histogram must not be cumulative: agg records one size per call")
	}
	if hist.Count != 7 || hist.Sum != 300 {
		t.Fatalf("count=%d sum=%v want 7/300", hist.Count, hist.Sum)
	}
	if len(hist.Buckets) != len(hist.Counts) {
		t.Fatalf("buckets=%d counts=%d", len(hist.Buckets), len(hist.Counts))
	}
	wantBucket := netSizeBucketIndex(300)
	if hist.Counts[wantBucket] != 7 {
		t.Fatalf("counts[%d]=%d want 7", wantBucket, hist.Counts[wantBucket])
	}
	total := int64(0)
	for _, count := range hist.Counts {
		total += count
	}
	if total != hist.Count {
		t.Fatalf("bucket total=%d want %d", total, hist.Count)
	}
	// A zero-byte observation cannot be bucketed; it must not be invented as
	// "at or below 64 bytes".
	empty := netSendSizeBuckets(3, 0)
	for i, count := range empty.Counts {
		if count != 0 {
			t.Fatalf("zero-byte sample landed in bucket %d", i)
		}
	}
}

func TestNetSizeHistogramPointValidates(t *testing.T) {
	hist := netSendSizeBuckets(2, 1500)
	point := HistogramPoint("npu_tcp_send_size_bytes", "bytes", hist, map[string]string{
		"pid": "pid:4242", "comm": "orinfer", "confidence": "probe", "device": "host",
	})
	point.Source = netEBPFSourceName
	point.Device = "host"
	point.MonoNS = 1
	point.WallNS = 1
	if err := point.Validate(); err != nil {
		t.Fatalf("histogram point does not validate: %v", err)
	}
}

func TestSanitizeNetCommRejectsUnsafeLabelValues(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"orinfer", "orinfer"},
		{"orinfer\n", "orinfer"},
		{"  aio-worker  ", "aio-worker"},
		{"node_0.main", "node_0.main"},
		{"a b", "a_b"},
		{"bad\"quote", ""},
		{"path/like", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := sanitizeNetComm(tc.in); got != tc.want {
			t.Fatalf("sanitizeNetComm(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
	long := strings.Repeat("x", 100)
	if got := len(sanitizeNetComm(long)); got != 32 {
		t.Fatalf("long comm truncated to %d bytes want 32", got)
	}
}

func TestNetMetricCatalogSizes(t *testing.T) {
	// The catalog itself is owned by driver_catalog.go; this source must not
	// rename or extend it. Guard against silently adding a ninth metric.
	if got := len(NetRequestedMetrics()); got != 8 {
		t.Fatalf("NetRequestedMetrics len=%d want 8", got)
	}
}

// The retransmit and loss hooks fire from two contexts: the retransmit timer in
// softirq (tgid 0, unattributable) and the sender's own synchronous call (tgid
// of the workload). Measured with bpftrace on the reference host over 30s:
// 21 calls, 4 attributable to orinfer, 16 at tgid 0.
//
// So the metrics DO produce data and must be reported available. An earlier
// revision called them unavailable on the theory that attribution was
// impossible; that hid the synchronous half. What must not regress is the
// accompanying reason, which tells the reader the number is a lower bound.
func TestNetMetricStatusReportsRetransAsPartialCoverage(t *testing.T) {
	for _, name := range []string{"npu_tcp_retrans_total", "npu_tcp_loss_total"} {
		status, reason := netMetricStatus(name, netGroupTCPRetrans, true, "")
		if status != "available" {
			t.Fatalf("%s status = %q, want available (the synchronous half is attributable)", name, status)
		}
		if !strings.Contains(reason, "partial_coverage") {
			t.Fatalf("%s reason = %q, want the partial_coverage explanation", name, reason)
		}
		if !strings.Contains(reason, "LOWER BOUND") {
			t.Fatalf("%s reason = %q must state the count is a lower bound", name, reason)
		}
	}
	// The ratio inherits both caveats: zero denominator and lower-bound numerator.
	_, ratioReason := netMetricStatus("npu_tcp_retrans_ratio", netGroupTCPRetrans, true, "")
	if !strings.Contains(ratioReason, "omitted_when_denominator_zero") {
		t.Fatalf("ratio reason = %q, want the denominator rule", ratioReason)
	}
	if !strings.Contains(ratioReason, "lower bound") {
		t.Fatalf("ratio reason = %q must carry the lower-bound caveat", ratioReason)
	}
}

// The process-context probes do attribute correctly, so their status must stay
// available. This is the contrast that proves the rule above is targeted rather
// than a blanket "network is unavailable".
func TestNetMetricStatusKeepsProcessContextProbesAvailable(t *testing.T) {
	cases := []struct {
		name  string
		group uint32
	}{
		{"npu_tcp_send_ops_total", netGroupTCPSend},
		{"npu_tcp_recv_ops_total", netGroupTCPRecv},
		{"npu_dev_xmit_ops_total", netGroupDevXmit},
	}
	for _, c := range cases {
		status, reason := netMetricStatus(c.name, c.group, true, "")
		if status != "available" {
			t.Fatalf("%s status = %q, want available", c.name, status)
		}
		if reason != "" {
			t.Fatalf("%s reason = %q, want empty", c.name, reason)
		}
	}
}

// A failed attach must still win over the softirq explanation: the reason has to
// describe why this run has no data, and an unloaded object is the real cause.
func TestNetMetricStatusUnattachedKeepsFailureReason(t *testing.T) {
	status, reason := netMetricStatus("npu_tcp_retrans_total", netGroupTCPRetrans, false, "symbol_not_found")
	if status != "unavailable" || reason != "symbol_not_found" {
		t.Fatalf("status = %q reason = %q, want unavailable/symbol_not_found", status, reason)
	}
}
