package metrics

import (
	"context"
	"strings"
	"testing"
	"time"
)

// msprofReader feeds canned docker/msprof output so the CSV parsing and the
// metric naming can be tested without a device.
type msprofReader struct {
	coreCSV   string
	vectorCSV string
	calls     []string
}

func (m *msprofReader) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	m.calls = append(m.calls, name+" "+strings.Join(args, " "))
	joined := strings.Join(args, " ")
	for _, a := range args {
		if strings.Contains(a, "ai_vector_core_utilization") {
			if m.vectorCSV == "" {
				return nil, nil
			}
			return []byte(m.vectorCSV), nil
		}
		if strings.Contains(a, "ai_core_utilization") {
			return []byte(m.coreCSV), nil
		}
	}
	// msprof run, rm, etc.
	_ = joined
	return nil, nil
}

func TestMSProfCollectParsesCoreAndVectorRatios(t *testing.T) {
	reader := &msprofReader{
		coreCSV: "Device_id,Core ID,mac_ratio,scalar_ratio,mte1_ratio,mte2_ratio,fixpipe_ratio,icache_miss_rate\n" +
			"0,Core0,0.101,0.344,0.143,0.548,0.032,0.01\n" +
			"0,Core1,0.200,0.100,0.100,0.500,0.050,0.02\n",
		vectorCSV: "Device_id,Core ID,vec_ratio,mac_ratio,scalar_ratio,mte1_ratio,mte2_ratio,mte3_ratio,icache_miss_rate,memory_bound\n" +
			"0,Core25,0.089,0.0,0.226,0.0,0.133,0.036,0.042,1.494\n",
	}
	src := NewMSProfSource("", "msprof", []int{0}, time.Minute, time.Minute)
	src.Runner = reader.run

	points, warnings, err := src.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}

	found := map[string]float64{}
	for _, p := range points {
		key := p.Name + "|" + p.Labels["core"] + "|" + p.Device
		if p.Value != nil {
			found[key] = *p.Value
		}
	}
	cases := []struct {
		key  string
		want float64
	}{
		{"npu_ai_core_mac_ratio|Core0|NPU-0", 0.101},
		{"npu_ai_core_mte2_ratio|Core0|NPU-0", 0.548},
		{"npu_ai_core_fixpipe_ratio|Core1|NPU-0", 0.05},
		{"npu_ai_vector_core_vec_ratio|Core25|NPU-0", 0.089},
		{"npu_ai_vector_core_memory_bound|Core25|NPU-0", 1.494},
	}
	for _, c := range cases {
		got, ok := found[c.key]
		if !ok {
			t.Errorf("missing series %s", c.key)
			continue
		}
		if diff := got - c.want; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("%s = %v, want %v", c.key, got, c.want)
		}
	}
}

func TestMSProfCollectReportsMissingCSV(t *testing.T) {
	reader := &msprofReader{coreCSV: ""}
	src := NewMSProfSource("", "msprof", []int{3}, time.Minute, time.Minute)
	src.Runner = reader.run

	_, warnings, err := src.Collect(context.Background())
	if err == nil {
		t.Fatal("expected an error when no rows parse")
	}
	joined := strings.Join(warnings, " ")
	if !strings.Contains(joined, "device 3") {
		t.Fatalf("warnings should name the device, got %v", warnings)
	}
}

func TestMSProfSourceUsesDockerExecWhenContainerSet(t *testing.T) {
	reader := &msprofReader{coreCSV: "Device_id,Core ID,mac_ratio\n0,Core0,0.5\n"}
	src := NewMSProfSource("<WORKLOAD_CONTAINER>", "msprof", []int{0}, time.Minute, time.Minute)
	src.Runner = reader.run

	if _, _, err := src.Collect(context.Background()); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	var sawDocker bool
	for _, call := range reader.calls {
		if strings.HasPrefix(call, "docker exec <WORKLOAD_CONTAINER>") {
			sawDocker = true
			break
		}
	}
	if !sawDocker {
		t.Fatalf("expected docker exec prefix, calls=%v", reader.calls)
	}
}
