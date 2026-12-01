package analytics

import (
	"testing"
)

func hccsRow(device, lane, metric string, delta, rate float64, resets int) Row {
	return Row{
		Metric: metric, Device: device, Kind: "counter",
		Group: map[string]string{"lane": lane},
		Delta: delta, RateSec: rate, Resets: resets,
	}
}

func TestEvaluateHCCSFlagsRetryGrowth(t *testing.T) {
	rows := []Row{
		hccsRow("NPU-0", "0", "npu_hccs_retry_total", 3, 0.5, 0),
		hccsRow("NPU-0", "0", "npu_hccs_error_total", 0, 0, 0),
	}
	verdicts := EvaluateHCCS(rows)
	if len(verdicts) != 1 || verdicts[0].Code != "hccs_link_error" {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	if verdicts[0].Severity != SeverityCritical || verdicts[0].Confidence != "high" {
		t.Fatalf("severity/confidence = %s/%s", verdicts[0].Severity, verdicts[0].Confidence)
	}
	if len(verdicts[0].Evidence) != 1 {
		t.Fatalf("evidence = %+v", verdicts[0].Evidence)
	}
}

func TestEvaluateHCCSQuietLinksProduceNoVerdict(t *testing.T) {
	rows := []Row{
		hccsRow("NPU-0", "0", "npu_hccs_retry_total", 0, 0, 0),
		hccsRow("NPU-1", "0", "npu_hccs_error_total", 0, 0, 0),
	}
	if verdicts := EvaluateHCCS(rows); len(verdicts) != 0 {
		t.Fatalf("unexpected verdicts: %+v", verdicts)
	}
}

func TestEvaluateHCCSTrafficSkewIsMediumConfidenceWithCounterEvidence(t *testing.T) {
	rows := []Row{
		hccsRow("NPU-0", "0", "npu_hccs_tx_bytes_total", 0, 100, 0),
		hccsRow("NPU-1", "0", "npu_hccs_tx_bytes_total", 0, 30, 0),
	}
	verdicts := EvaluateHCCS(rows)
	if len(verdicts) != 1 || verdicts[0].Code != "hccs_traffic_skew" {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	if verdicts[0].Confidence != "medium" {
		t.Fatalf("skew must not be high confidence, got %s", verdicts[0].Confidence)
	}
	if len(verdicts[0].CounterEvidence) == 0 {
		t.Fatal("skew verdict must state its alternative explanation")
	}
}

func TestEvaluateHCCSBalancedTrafficProducesNoSkew(t *testing.T) {
	rows := []Row{
		hccsRow("NPU-0", "0", "npu_hccs_tx_bytes_total", 0, 100, 0),
		hccsRow("NPU-1", "0", "npu_hccs_tx_bytes_total", 0, 90, 0),
	}
	if verdicts := EvaluateHCCS(rows); len(verdicts) != 0 {
		t.Fatalf("unexpected verdicts: %+v", verdicts)
	}
}

func TestEvaluateCountersReportsResets(t *testing.T) {
	rows := []Row{{Metric: "npu_ioctl_total", Device: "host", Kind: "counter", Resets: 2}}
	verdicts := Evaluate(rows)
	if len(verdicts) != 1 || verdicts[0].Code != "counter_reset" {
		t.Fatalf("verdicts = %+v", verdicts)
	}
}

func TestEvaluateOrdersBySeverity(t *testing.T) {
	rows := []Row{
		{Metric: "npu_ioctl_total", Device: "host", Kind: "counter", Resets: 1},
		hccsRow("NPU-0", "0", "npu_hccs_error_total", 5, 1, 0),
	}
	verdicts := Evaluate(rows)
	if len(verdicts) != 2 {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	if verdicts[0].Severity != SeverityCritical {
		t.Fatalf("critical must sort first, got %s", verdicts[0].Severity)
	}
}

// The production shape: requests_running>0 while generated_tokens_total does not
// advance. A utilization view cannot tell this apart from "idle".
func TestEvaluateStallFiresWhenTokensStopButRequestsRemain(t *testing.T) {
	rows := []Row{
		{Metric: "orinfer_requests_running", Kind: "gauge", Max: 30,
			WindowStartNS: 0, WindowEndNS: 20 * 1e9},
		{Metric: "orinfer_generated_tokens_total", Kind: "counter", Delta: 0,
			WindowStartNS: 0, WindowEndNS: 20 * 1e9},
	}
	verdicts := EvaluateStall(rows)
	if len(verdicts) != 1 || verdicts[0].Code != "engine_stalled" {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	if verdicts[0].Confidence != "high" || verdicts[0].Severity != SeverityCritical {
		t.Fatalf("severity/confidence = %s/%s", verdicts[0].Severity, verdicts[0].Confidence)
	}
	if len(verdicts[0].CounterEvidence) == 0 {
		t.Fatal("stall verdict must state the prefill/long-request alternative")
	}
}

func TestEvaluateStallQuietWhenTokensProgress(t *testing.T) {
	rows := []Row{
		{Metric: "orinfer_requests_running", Kind: "gauge", Max: 30, WindowEndNS: 20 * 1e9},
		{Metric: "orinfer_generated_tokens_total", Kind: "counter", Delta: 4263, WindowEndNS: 20 * 1e9},
	}
	if verdicts := EvaluateStall(rows); len(verdicts) != 0 {
		t.Fatalf("unexpected verdicts: %+v", verdicts)
	}
}

func TestEvaluateStallNeedsEnoughCoverage(t *testing.T) {
	rows := []Row{
		{Metric: "orinfer_requests_running", Kind: "gauge", Max: 30, WindowEndNS: 5 * 1e9},
		{Metric: "orinfer_generated_tokens_total", Kind: "counter", Delta: 0, WindowEndNS: 5 * 1e9},
	}
	if verdicts := EvaluateStall(rows); len(verdicts) != 0 {
		t.Fatal("a 5s window is too short to call a stall")
	}
}

// The numbers below are the shape measured on a real 910B2 host: 4415 memcpys/s
// with 91% under 1KB, 13972 IOVA allocs/s, and an rcache that misses every time.
func iovaRow(metric, path string, rate float64) Row {
	row := Row{Metric: metric, Kind: "counter", RateSec: rate}
	if path != "" {
		row.Group = map[string]string{"path": path}
	}
	return row
}

func TestEvaluateIOVASmallPkgAmplification(t *testing.T) {
	rows := []Row{
		{Metric: "npu_memcpy_small_pkg_ratio", Kind: "gauge", Mean: 0.91},
		iovaRow("npu_memcpy_ops_total", "", 4415),
		iovaRow("npu_dma_map_ops_total", "", 4855),
		iovaRow("npu_iova_alloc_ops_total", "", 13972),
		iovaRow("npu_iova_rcache_get_total", "", 3000),
		iovaRow("npu_iova_rcache_miss_total", "", 2990),
	}
	var found *Verdict
	verdicts := EvaluateIOVA(rows)
	for i := range verdicts {
		if verdicts[i].Code == "iova_smallpkg_amplification" {
			found = &verdicts[i]
		}
	}
	if found == nil {
		t.Fatalf("expected iova_smallpkg_amplification, got %+v", verdicts)
	}
	if found.Severity != SeverityWarning || found.Confidence != "high" {
		t.Fatalf("severity/confidence = %s/%s", found.Severity, found.Confidence)
	}
	if len(found.CounterEvidence) == 0 {
		t.Fatal("a ratio verdict without counter-evidence invites blind trust")
	}
}

// Each signal alone is explainable; all three together are the pathology. A
// workload that copies large buffers must not produce this verdict even when it
// allocates one IOVA per copy.
func TestEvaluateIOVASmallPkgNeedsAllThreeSignals(t *testing.T) {
	largeCopies := []Row{
		{Metric: "npu_memcpy_small_pkg_ratio", Kind: "gauge", Mean: 0.10},
		iovaRow("npu_memcpy_ops_total", "", 400),
		iovaRow("npu_dma_map_ops_total", "", 400),
		iovaRow("npu_iova_rcache_get_total", "", 100),
		iovaRow("npu_iova_rcache_miss_total", "", 100),
	}
	if verdicts := EvaluateIOVA(largeCopies); len(verdicts) != 0 {
		t.Fatalf("large copies must not be called amplification: %+v", verdicts)
	}

	healthyCache := []Row{
		{Metric: "npu_memcpy_small_pkg_ratio", Kind: "gauge", Mean: 0.95},
		iovaRow("npu_memcpy_ops_total", "", 4415),
		iovaRow("npu_dma_map_ops_total", "", 4855),
		iovaRow("npu_iova_rcache_get_total", "", 10000),
		iovaRow("npu_iova_rcache_miss_total", "", 100),
	}
	if verdicts := EvaluateIOVA(healthyCache); len(verdicts) != 0 {
		t.Fatalf("a working rcache must not be called amplification: %+v", verdicts)
	}
}

// Measured: alloc_iova_fast 218k with free_iova_fast = 0 and free_iova = 0.
func TestEvaluateIOVAReleaseAnomaly(t *testing.T) {
	rows := []Row{
		iovaRow("npu_iova_fastpath_total", "", 21825),
		iovaRow("npu_iova_free_total", "fast", 0),
		iovaRow("npu_iova_free_total", "slow", 0),
	}
	verdicts := EvaluateIOVA(rows)
	if len(verdicts) != 1 || verdicts[0].Code != "iova_release_anomaly" {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	if verdicts[0].Severity != SeverityWarning || verdicts[0].Confidence != "medium" {
		t.Fatalf("severity/confidence = %s/%s", verdicts[0].Severity, verdicts[0].Confidence)
	}
	if len(verdicts[0].CounterEvidence) == 0 {
		t.Fatal("pooled buffers explain alloc>free; the verdict must say so")
	}
}

// A low allocation rate makes "zero frees" meaningless: nothing was allocated.
func TestEvaluateIOVAReleaseAnomalyNeedsRealRate(t *testing.T) {
	rows := []Row{
		iovaRow("npu_iova_fastpath_total", "", 12),
		iovaRow("npu_iova_free_total", "fast", 0),
	}
	if verdicts := EvaluateIOVA(rows); len(verdicts) != 0 {
		t.Fatalf("12 allocs/s is not evidence of an anomaly: %+v", verdicts)
	}
}

// Normal churn: allocations are matched by releases, so nothing is reported.
func TestEvaluateIOVAReleaseBalanced(t *testing.T) {
	rows := []Row{
		iovaRow("npu_iova_fastpath_total", "", 20000),
		iovaRow("npu_iova_free_total", "fast", 19500),
	}
	if verdicts := EvaluateIOVA(rows); len(verdicts) != 0 {
		t.Fatalf("balanced alloc/free must stay quiet: %+v", verdicts)
	}
}

// No IOVA data at all (probe unavailable) must produce no verdicts rather than
// an "amplification = 0%" or "release = NaN" false statement.
func TestEvaluateIOVASilentProbesProduceNothing(t *testing.T) {
	rows := []Row{{Metric: "npu_iova_alloc_ops_total", Kind: "counter", RateSec: 0}}
	if verdicts := EvaluateIOVA(rows); len(verdicts) != 0 {
		t.Fatalf("unexpected verdicts: %+v", verdicts)
	}
}

// Evaluate must include the IOVA rules in its ordered output.
func TestEvaluateIncludesIOVA(t *testing.T) {
	rows := []Row{
		{Metric: "npu_memcpy_small_pkg_ratio", Kind: "gauge", Mean: 0.91},
		iovaRow("npu_memcpy_ops_total", "", 4415),
		iovaRow("npu_dma_map_ops_total", "", 4855),
		iovaRow("npu_iova_rcache_get_total", "", 3000),
		iovaRow("npu_iova_rcache_miss_total", "", 3000),
		iovaRow("npu_iova_fastpath_total", "", 20000),
		iovaRow("npu_iova_free_total", "fast", 0),
	}
	codes := map[string]bool{}
	for _, verdict := range Evaluate(rows) {
		codes[verdict.Code] = true
	}
	if !codes["iova_smallpkg_amplification"] || !codes["iova_release_anomaly"] {
		t.Fatalf("Evaluate codes = %v, want both IOVA verdicts", codes)
	}
}
