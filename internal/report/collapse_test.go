package report

import (
	"testing"

	"cann-ebpf/internal/metrics"
)

func drvPoint(name string, tid, fd string, value float64, ts int64, kind metrics.Kind) metrics.Point {
	p := metrics.Point{
		Schema: metrics.SchemaV1, Name: name, Kind: kind, Unit: "count", Device: "NPU-0", Source: "driver-ebpf",
		MonoNS: ts, WallNS: ts, Value: &value,
		Labels: map[string]string{"handler": "trs_ioctl", "tid": tid, "fd": fd, "cgroup": "/docker/x"},
	}
	return p
}

// Dropping tid/fd must collapse the per-thread series into one, summing the
// counters so the operation total is preserved rather than the series count.
func TestReportSeriesKeyCollapsesDriverLabels(t *testing.T) {
	a := drvPoint("npu_ioctl_total", "100", "5", 10, 1e9, metrics.KindCounter)
	b := drvPoint("npu_ioctl_total", "200", "5", 20, 1e9, metrics.KindCounter)

	keyA, collapsedA := reportSeriesKey(a)
	keyB, _ := reportSeriesKey(b)
	if !collapsedA {
		t.Fatal("driver series should be marked collapsed")
	}
	if keyA != keyB {
		t.Fatalf("keys should match after collapse:\n%s\n%s", keyA, keyB)
	}
}

func TestReportSeriesKeyKeepsOtherSourcesIntact(t *testing.T) {
	p := metrics.Point{Schema: metrics.SchemaV1, Name: "npu_hbm_used_ratio", Kind: metrics.KindGauge, Unit: "ratio", Source: "npu-smi", Device: "NPU-0"}
	key, collapsed := reportSeriesKey(p)
	if collapsed {
		t.Fatal("npu-smi must not collapse")
	}
	if key != metrics.SeriesKey(p) {
		t.Fatal("key should be identical for non-collapsing sources")
	}
}

func TestCoalescePointsSumsCountersAndMaxesGauges(t *testing.T) {
	counters := []metricPoint{{T: 1, V: 10}, {T: 1, V: 20}, {T: 2, V: 5}}
	summed := coalescePoints(counters, metrics.KindCounter)
	if len(summed) != 2 || summed[0].V != 30 || summed[1].V != 5 {
		t.Fatalf("counter coalesce = %+v", summed)
	}

	gauges := []metricPoint{{T: 1, V: 10}, {T: 1, V: 40}, {T: 1, V: 25}}
	maxed := coalescePoints(gauges, metrics.KindGauge)
	if len(maxed) != 1 || maxed[0].V != 40 {
		t.Fatalf("gauge coalesce = %+v", maxed)
	}
}

func TestLoadMetricsCollapsesDriverSeries(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/metrics.jsonl"
	var points []metrics.Point
	for tid := 0; tid < 5; tid++ {
		points = append(points, drvPoint("npu_ioctl_total", itoa(int64(tid)), "5", float64(10*(tid+1)), 1e9, metrics.KindCounter))
		points = append(points, drvPoint("npu_ioctl_total", itoa(int64(tid)), "5", float64(10*(tid+1)+5), 2e9, metrics.KindCounter))
	}
	writeMetricPoints(t, path, points)

	data, err := LoadMetrics(path, MetricsOptions{MaxSeries: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Series) != 1 {
		t.Fatalf("want 1 collapsed series, got %d", len(data.Series))
	}
	if data.Series[0].Count != 2 {
		t.Fatalf("want 2 timestamps, got %d", data.Series[0].Count)
	}
}
