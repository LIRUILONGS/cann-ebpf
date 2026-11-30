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
