package analytics

import "testing"

func pipeRow(metric string, mean float64) Row {
	return Row{Metric: metric, Kind: "gauge", Mean: mean, Count: 10}
}

// The measured production shape: mac 0.12, mte2 0.57, nothing above 0.63.
func TestDeviceUtilizationFlagsIdlePipes(t *testing.T) {
	rows := []Row{
		pipeRow("npu_ai_core_mac_ratio", 0.128),
		pipeRow("npu_ai_core_mte2_ratio", 0.624),
		pipeRow("npu_ai_core_mte1_ratio", 0.185),
		pipeRow("npu_ai_core_scalar_ratio", 0.287),
		pipeRow("npu_ai_vector_core_vec_ratio", 0.094),
	}
	verdicts := EvaluateDeviceUtilization(rows)
	if len(verdicts) != 1 || verdicts[0].Code != "device_pipes_underutilized" {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	if len(verdicts[0].CounterEvidence) < 2 {
		t.Fatal("must state the sampling and small-batch alternatives")
	}
	if len(verdicts[0].Evidence) == 0 {
		t.Fatal("must carry the pipe values")
	}
}

// A busy device must not be flagged: one pipe near saturation means the work is
// there, even if other pipes idle.
func TestDeviceUtilizationQuietWhenAPipeIsBusy(t *testing.T) {
	rows := []Row{
		pipeRow("npu_ai_core_mac_ratio", 0.92),
		pipeRow("npu_ai_core_mte2_ratio", 0.61),
		pipeRow("npu_ai_core_scalar_ratio", 0.30),
	}
	if verdicts := EvaluateDeviceUtilization(rows); len(verdicts) != 0 {
		t.Fatalf("unexpected verdicts: %+v", verdicts)
	}
}

func TestDeviceUtilizationNeedsEnoughPipes(t *testing.T) {
	rows := []Row{
		pipeRow("npu_ai_core_mac_ratio", 0.10),
		pipeRow("npu_ai_core_mte2_ratio", 0.20),
	}
	if verdicts := EvaluateDeviceUtilization(rows); len(verdicts) != 0 {
		t.Fatal("two pipe families are not a utilization picture")
	}
}

func TestDeviceUtilizationPrefersP50(t *testing.T) {
	row := pipeRow("npu_ai_core_mac_ratio", 0.90)
	row.Percentiles = map[string]float64{"p50": 0.11}
	rows := []Row{
		row,
		pipeRow("npu_ai_core_mte2_ratio", 0.30),
		pipeRow("npu_ai_core_scalar_ratio", 0.25),
	}
	if verdicts := EvaluateDeviceUtilization(rows); len(verdicts) != 1 {
		t.Fatalf("a low p50 with a high mean should still read as idle: %+v", verdicts)
	}
}
