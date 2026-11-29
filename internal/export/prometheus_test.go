package export

import (
	"strings"
	"testing"

	"cann-ebpf/internal/metrics"
)

func ptr(v float64) *float64 { return &v }

func TestRenderMetricsGaugeAndLabels(t *testing.T) {
	points := []metrics.Point{
		{Name: "npu_hbm_used_ratio", Kind: metrics.KindGauge, Unit: "ratio",
			Value: ptr(0.93), Device: "NPU-0", Labels: map[string]string{"device": "NPU-0"}},
	}
	out := RenderMetrics(points)
	if !strings.Contains(out, "# TYPE npu_hbm_used_ratio gauge") {
		t.Fatalf("missing TYPE line:\n%s", out)
	}
	if !strings.Contains(out, `npu_hbm_used_ratio{device="NPU-0"} 0.93`) {
		t.Fatalf("missing sample:\n%s", out)
	}
}

func TestRenderMetricsCounterKeepsTotalAndType(t *testing.T) {
	points := []metrics.Point{
		{Name: "npu_ioctl_total", Kind: metrics.KindCounter, Value: ptr(42),
			Labels: map[string]string{"handler": "trs_ioctl"}},
	}
	out := RenderMetrics(points)
	if !strings.Contains(out, "# TYPE npu_ioctl_total counter") {
		t.Fatalf("counter type missing:\n%s", out)
	}
	if !strings.Contains(out, `npu_ioctl_total{handler="trs_ioctl"} 42`) {
		t.Fatalf("counter sample missing:\n%s", out)
	}
}

func TestRenderMetricsHistogramHasBucketSumCount(t *testing.T) {
	points := []metrics.Point{
		{Name: "npu_ioctl_latency_ns", Kind: metrics.KindHistogram,
			Labels: map[string]string{"handler": "hdcdrv_ioctl"},
			Histogram: &metrics.Histogram{
				Buckets: []float64{1000, 2000}, Counts: []int64{3, 5},
				Sum: 7000, Count: 5, Cumulative: true,
			}},
	}
	out := RenderMetrics(points)
	for _, want := range []string{
		"# TYPE npu_ioctl_latency_ns histogram",
		`npu_ioctl_latency_ns_bucket{handler="hdcdrv_ioctl",le="1000"} 3`,
		`npu_ioctl_latency_ns_bucket{handler="hdcdrv_ioctl",le="2000"} 5`,
		`npu_ioctl_latency_ns_bucket{handler="hdcdrv_ioctl",le="+Inf"} 5`,
		`npu_ioctl_latency_ns_count{handler="hdcdrv_ioctl"} 5`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestRenderMetricsDropsInvalidName(t *testing.T) {
	points := []metrics.Point{
		{Name: "bad-name-with-dash", Kind: metrics.KindGauge, Value: ptr(1)},
		{Name: "good_name", Kind: metrics.KindGauge, Value: ptr(2)},
	}
	out := RenderMetrics(points)
	if strings.Contains(out, "bad-name") {
		t.Fatalf("invalid name must be dropped, got:\n%s", out)
	}
	if !strings.Contains(out, "good_name 2") {
		t.Fatalf("valid metric missing:\n%s", out)
	}
}

func TestRenderMetricsEscapesLabelValues(t *testing.T) {
	points := []metrics.Point{
		{Name: "m", Kind: metrics.KindGauge, Value: ptr(1),
			Labels: map[string]string{"op": `a"b\nc`}},
	}
	out := RenderMetrics(points)
	if !strings.Contains(out, `op="a\"b\\nc"`) {
		t.Fatalf("label not escaped:\n%s", out)
	}
}

// Regression: device and source are struct fields, not labels. Dropping them
// collapsed all eight cards into a single Prometheus series.
func TestRenderMetricsKeepsDeviceAndSource(t *testing.T) {
	points := []metrics.Point{
		{Name: "npu_hbm_used_ratio", Kind: metrics.KindGauge, Value: ptr(0.93), Device: "NPU-0", Source: "npu-smi"},
		{Name: "npu_hbm_used_ratio", Kind: metrics.KindGauge, Value: ptr(0.81), Device: "NPU-1", Source: "npu-smi"},
	}
	out := RenderMetrics(points)
	for _, want := range []string{
		`npu_hbm_used_ratio{device="NPU-0",source="npu-smi"} 0.93`,
		`npu_hbm_used_ratio{device="NPU-1",source="npu-smi"} 0.81`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// Regression: a scrape must expose the newest value per series, not the whole
// history. Emitting every sample turned a 75s run into a 40 MB response.
func TestRenderMetricsKeepsOnlyLatestPerSeries(t *testing.T) {
	points := []metrics.Point{
		{Name: "npu_hbm_used_ratio", Kind: metrics.KindGauge, Value: ptr(0.10), Device: "NPU-0", MonoNS: 1},
		{Name: "npu_hbm_used_ratio", Kind: metrics.KindGauge, Value: ptr(0.20), Device: "NPU-0", MonoNS: 2},
		{Name: "npu_hbm_used_ratio", Kind: metrics.KindGauge, Value: ptr(0.30), Device: "NPU-0", MonoNS: 3},
	}
	out := RenderMetrics(points)
	if strings.Count(out, "npu_hbm_used_ratio{") != 1 {
		t.Fatalf("want one sample per series, got:\n%s", out)
	}
	if !strings.Contains(out, "0.3") {
		t.Fatalf("latest value missing:\n%s", out)
	}
	if strings.Contains(out, "}) 0.1") || strings.Contains(out, "}) 0.2") {
		t.Fatalf("stale values leaked:\n%s", out)
	}
}
