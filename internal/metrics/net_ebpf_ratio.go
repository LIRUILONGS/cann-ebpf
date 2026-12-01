package metrics

import "strings"

// This file holds the platform-independent pieces of the network reduction.
//
// They live outside net_ebpf_linux.go / net_ebpf_other.go so that they compile
// and are unit-tested on the developer's Windows box, where the BPF loader is
// not built. Nothing here touches a kernel or a file.

// netHistBounds is the integer form of the 24 size buckets in size_bucket()
// (mem_net.bpf.c). It is the single source of truth for the bucket ladder; the
// linux loader derives its float bound list from it, so the two can never
// disagree.
var netHistBounds = []uint64{
	64, 128, 256, 512, 1024, 2048, 4096, 8192,
	16384, 32768, 65536, 131072, 262144, 524288, 1048576, 2097152,
	4194304, 8388608, 16777216, 33554432, 67108864, 268435456, 1073741824,
}

// netHistBuckets is MEMNET_HIST_BUCKETS: the ladder above plus the overflow
// bucket (size_bucket() returns 23 for anything above 1 GiB).
const netHistBuckets = 24

// Network probe group ids. These come from mem_net.bpf.c and are part of the
// C/Go ABI, so they are hard-coded on purpose: a rename in the .c must never
// silently re-point a Go metric. They live here rather than in the linux loader
// so the pure status logic and the cross-platform tests can use them.
const (
	netGroupTCPSend    = 20 // G_TCP_SEND,    sub 0, agg.bytes = tcp_sendmsg size
	netGroupTCPRecv    = 21 // G_TCP_RECV,    sub 0
	netGroupTCPRetrans = 22 // G_TCP_RETRANS, sub 0 = retransmit, 1 = enter_loss
	netGroupTCPConn    = 23 // G_TCP_CONN,    no probe emits it today
	netGroupDevXmit    = 24 // G_DEV_XMIT,    sub 0

	// Values of G_TCP_RETRANS.sub. They are sub-keys, not probe ids.
	netRetransSubRetrans = 0 // tcp_retransmit_skb
	netRetransSubLoss    = 1 // tcp_enter_loss
)

// netSizeBucketIndex reproduces size_bucket() from mem_net.bpf.c:
// size <= bounds[i] lands in bucket i, anything above the last bound lands in
// the overflow bucket netHistBuckets-1 (the C returns 23 there).
func netSizeBucketIndex(bytes uint64) int {
	for i, bound := range netHistBounds {
		if bytes <= bound {
			return i
		}
	}
	return netHistBuckets - 1
}

// netSizeHistogramBounds is the schema-facing bound list: the integer ladder
// plus one finite upper bound for the overflow bucket. size_bucket() clamps
// every size above 1 GiB into bucket 23, so that bound only has to be finite
// and above any single tcp_sendmsg size; 4 GiB satisfies both.
func netSizeHistogramBounds() []float64 {
	out := make([]float64, 0, netHistBuckets)
	for _, bound := range netHistBounds {
		out = append(out, float64(bound))
	}
	return append(out, 4294967296)
}

// netSendSizeBuckets builds a non-cumulative npu_tcp_send_size_bytes
// histogram from one agg row: (count observations, sum of sizes in bytes).
//
// It is deliberately non-cumulative because agg already holds one size per
// tcp_sendmsg call, so each call is a single observation. A zero-byte row is
// returned with an empty bucket set: placing it in bucket 0 would invent
// "sends of <=64B" that never happened.
//
// This lives here, not in net_ebpf_linux.go, so the bucket mapping is testable
// on any platform against the same tables the loader uses.
func netSendSizeBuckets(count, bytes uint64) Histogram {
	bounds := netSizeHistogramBounds()
	hist := Histogram{
		Buckets:    bounds,
		Counts:     make([]int64, len(bounds)),
		Sum:        float64(bytes),
		Count:      int64(count),
		Cumulative: false,
	}
	if bytes == 0 || count == 0 {
		return hist
	}
	hist.Counts[netSizeBucketIndex(bytes)] = int64(count)
	return hist
}

// sanitizeNetComm keeps /proc/<pid>/comm from becoming an unbounded or invalid
// label value. Kernel comms are at most 15 bytes, but they can contain
// characters (quotes, slashes, newlines) that break a dashboard or a label
// parser; an unexpected character makes the whole comm unusable rather than
// being escaped into something that silently differs from the real name.
func sanitizeNetComm(comm string) string {
	comm = strings.TrimSpace(comm)
	if comm == "" {
		return ""
	}
	var builder strings.Builder
	for _, r := range comm {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
			builder.WriteRune(r)
		case r == ' ':
			builder.WriteByte('_')
		default:
			return ""
		}
	}
	out := builder.String()
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

// netRetransRatioPoint builds npu_tcp_retrans_ratio: retransmissions divided by
// retransmissions plus send attempts, for one process.
//
// The zero-denominator rule is a contract, not an implementation detail: when
// retrans+send is 0 there is nothing to divide, so the point is OMITTED. It is
// never reported as 0 (which would claim "no retransmissions" on a process that
// sent nothing) and never as NaN (which the cann.metrics.v1 schema rejects). A
// plotted gap correctly reads "no data".
func netRetransRatioPoint(retrans, sendOps uint64, processGroup string) (Point, bool) {
	denominator := retrans + sendOps
	if denominator == 0 {
		return Point{}, false
	}
	labels := map[string]string{
		"process": processGroup, "confidence": "probe", "device": "host",
	}
	point := Gauge("npu_tcp_retrans_ratio", "ratio", float64(retrans)/float64(denominator), labels)
	// Identity fields are set directly rather than through netPoint, which is
	// declared by the platform-specific files and therefore not available when
	// this file is compiled on its own.
	point.Source = netEBPFSourceName
	point.Device = "host"
	return point, true
}

// netRetransSoftirqReason explains why the retransmit/loss counters cannot be
// attributed. Kept as one constant so the status gauge, the tests and the docs
// cannot drift apart.
const netRetransSoftirqReason = "softirq_context: tcp_retransmit_skb/tcp_enter_loss run outside the " +
	"target process, so bpf_get_current_pid_tgid() returns tgid 0 and the target_pids filter rejects every event"

// netMetricStatus decides (status, reason) for one requested network metric.
//
// The retransmit and loss probes attach successfully but can never match the
// target tgid: both kernel functions run in softirq context, where
// bpf_get_current_pid_tgid() reports ksoftirqd (tgid 0) rather than the socket
// owner. Measured with bpftrace on the reference host, tcp_retransmit_skb fired
// 8 times in 10s and every hit was @tgid[0], while /proc/net/snmp RetransSegs
// stayed flat. Calling those metrics "available" would present the resulting
// absent series as a measured zero, so they are reported unavailable with the
// cause spelled out.
func netMetricStatus(name string, group uint32, attached bool, failureReason string) (string, string) {
	if !attached {
		return "unavailable", failureReason
	}
	// The ratio is derived from the retransmit counters, so when those cannot be
	// attributed the ratio is unavailable for the SAME root cause. Checking the
	// group first means the reason names the real defect instead of blaming a
	// zero denominator that is itself a consequence of it.
	if group == netGroupTCPRetrans {
		return "unavailable", netRetransSoftirqReason
	}
	if name == "npu_tcp_retrans_ratio" {
		// Attached but process-scoped: the series only exists for a tgid that
		// attempted a send or lost a segment. Saying so keeps an absent series
		// from looking like a broken feed.
		return "available", "omitted_when_denominator_zero"
	}
	return "available", ""
}
