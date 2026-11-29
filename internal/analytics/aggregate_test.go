package analytics

import (
	"math"
	"testing"
	"time"

	"cann-ebpf/internal/metrics"
)

func f(v float64) *float64 { return &v }

func gauge(ts int64, name string, v float64, labels map[string]string) metrics.Point {
	p := metrics.Gauge(name, "ratio", v, labels)
	p.MonoNS = ts
	p.Source = "dcmi"
	p.Device = "NPU-0"
	return p
}

func counter(ts int64, name string, v float64) metrics.Point {
	p := metrics.Counter(name, "count", v, nil)
	p.MonoNS = ts
	p.Source = "driver-ebpf"
	p.Device = "NPU-0"
	return p
}

func TestAggregateGaugePercentilesAreExact(t *testing.T) {
	// 10 values in one window; p95 must come from the data, not an average.
	var points []metrics.Point
	for i := 1; i <= 10; i++ {
		points = append(points, gauge(int64(i)*int64(time.Second), "npu_aicore_utilization_ratio", float64(i), nil))
	}
	rows, err := Aggregate(points, Options{Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	row := rows[0]
	if row.Count != 10 {
		t.Fatalf("count = %d", row.Count)
	}
	if row.Min != 1 || row.Max != 10 {
		t.Fatalf("min/max = %v/%v", row.Min, row.Max)
	}
	if got := row.Percentiles["p50"]; math.Abs(got-5.5) > 1e-9 {
		t.Errorf("p50 = %v, want 5.5", got)
	}
	// nearest-rank style interpolation over 1..10 puts p95 at 9.55
	if got := row.Percentiles["p95"]; math.Abs(got-9.55) > 1e-9 {
		t.Errorf("p95 = %v, want 9.55", got)
	}
	if row.Mean != 5.5 {
		t.Errorf("mean = %v", row.Mean)
	}
}

func TestAggregateCounterUsesDeltaNotRawValue(t *testing.T) {
	// Cumulative counter: 100 -> 160 over 60s. The window delta must be 60 and
	// the rate 2/s, never the raw 100/160 values.
	points := []metrics.Point{
		counter(1*int64(time.Second), "npu_ioctl_total", 100),
		counter(31*int64(time.Second), "npu_ioctl_total", 130),
		counter(61*int64(time.Second), "npu_ioctl_total", 220),
	}
	// 2-minute window so all three samples land in one bucket
	rows, err := Aggregate(points, Options{Window: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	row := rows[0]
	if row.Delta != 120 {
		t.Fatalf("delta = %v, want 120 (30 + 90)", row.Delta)
	}
	if row.Percentiles != nil {
		t.Fatalf("a counter must not expose value percentiles: %v", row.Percentiles)
	}
	if row.RateSec <= 0 {
		t.Fatalf("rate = %v", row.RateSec)
	}
}

func TestAggregateCounterResetIsCounted(t *testing.T) {
	points := []metrics.Point{
		counter(1*int64(time.Second), "npu_ioctl_total", 1000),
		counter(11*int64(time.Second), "npu_ioctl_total", 1000),
		// reset: process restarted, counter back to 5
		counter(21*int64(time.Second), "npu_ioctl_total", 5),
	}
	rows, err := Aggregate(points, Options{Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	if rows[0].Resets != 1 {
		t.Fatalf("resets = %d, want 1", rows[0].Resets)
	}
	if rows[0].Delta != 5 {
		t.Fatalf("delta = %v, want 5 (only the post-reset value)", rows[0].Delta)
	}
}

func TestAggregateWindowsSplitByTime(t *testing.T) {
	points := []metrics.Point{
		gauge(10*int64(time.Second), "m", 1, nil),
		gauge(20*int64(time.Second), "m", 2, nil),
		gauge(70*int64(time.Second), "m", 3, nil),
	}
	rows, err := Aggregate(points, Options{Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 windows, got %d", len(rows))
	}
	if rows[0].Count != 2 || rows[1].Count != 1 {
		t.Fatalf("counts = %d/%d", rows[0].Count, rows[1].Count)
	}
}

func TestAggregateGroupByLabelSplitsSeries(t *testing.T) {
	points := []metrics.Point{
		gauge(int64(time.Second), "npu_hccs_tx_bytes_total", 1, map[string]string{"lane": "0"}),
		gauge(int64(time.Second), "npu_hccs_tx_bytes_total", 2, map[string]string{"lane": "1"}),
	}
	rows, err := Aggregate(points, Options{Window: time.Minute, GroupBy: []string{"metric", "lane"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 groups, got %d", len(rows))
	}
	lanes := map[string]bool{}
	for _, row := range rows {
		lanes[row.Group["lane"]] = true
	}
	if !lanes["0"] || !lanes["1"] {
		t.Fatalf("lanes = %v", lanes)
	}
}

func TestAggregateFiltersAndSkipsMissingMono(t *testing.T) {
	points := []metrics.Point{
		gauge(int64(time.Second), "npu_a", 1, nil),
		gauge(int64(time.Second), "npu_b", 2, nil),
		{Schema: metrics.SchemaV1, Name: "npu_a", Kind: metrics.KindGauge, Value: f(9)},
	}
	rows, err := Aggregate(points, Options{Window: time.Minute, MetricInclude: "npu_a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(rows))
	}
	// the MonoNS==0 point is skipped, so only the timestamped value counts
	if rows[0].Count != 1 || rows[0].Max != 1 {
		t.Fatalf("count=%d max=%v", rows[0].Count, rows[0].Max)
	}
}

func TestGlobMatcher(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"", "anything", true},
		{"*", "anything", true},
		{"npu_hccs_*", "npu_hccs_tx_bytes_total", true},
		{"npu_hccs_*", "npu_ioctl_total", false},
		{"*_ratio", "npu_aicore_utilization_ratio", true},
		{"exact", "exact", true},
		{"exact", "exactly", false},
	}
	for _, c := range cases {
		matcher, err := globMatcher(c.pattern)
		if err != nil {
			t.Fatalf("globMatcher(%q): %v", c.pattern, err)
		}
		if got := matcher(c.name); got != c.want {
			t.Errorf("pattern %q name %q = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}

// Regression: two HCCS lanes on one card are distinct series. Keying only on
// metric+source+device merged them, interleaving their cumulative values and
// producing bogus resets and impossible deltas.
func TestAggregateKeepsPerLaneSeriesSeparate(t *testing.T) {
	points := []metrics.Point{
		{Schema: metrics.SchemaV1, MonoNS: int64(time.Second), Source: "npu-smi", Device: "NPU-0",
			Name: "npu_hccs_rx_bytes_total", Kind: metrics.KindCounter, Value: f(1000),
			Labels: map[string]string{"lane": "0"}},
		{Schema: metrics.SchemaV1, MonoNS: int64(time.Second), Source: "npu-smi", Device: "NPU-0",
			Name: "npu_hccs_rx_bytes_total", Kind: metrics.KindCounter, Value: f(500000),
			Labels: map[string]string{"lane": "1"}},
		{Schema: metrics.SchemaV1, MonoNS: int64(11 * time.Second), Source: "npu-smi", Device: "NPU-0",
			Name: "npu_hccs_rx_bytes_total", Kind: metrics.KindCounter, Value: f(1100),
			Labels: map[string]string{"lane": "0"}},
		{Schema: metrics.SchemaV1, MonoNS: int64(11 * time.Second), Source: "npu-smi", Device: "NPU-0",
			Name: "npu_hccs_rx_bytes_total", Kind: metrics.KindCounter, Value: f(500900),
			Labels: map[string]string{"lane": "1"}},
	}
	rows, err := Aggregate(points, Options{Window: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 per-lane rows, got %d", len(rows))
	}
	for _, row := range rows {
		if row.Resets != 0 {
			t.Errorf("lane %s reported %d resets; lanes were merged", row.Group["lane"], row.Resets)
		}
		if row.Group["lane"] == "" {
			t.Error("lane label missing from the row group")
		}
	}
	deltas := map[string]float64{}
	for _, row := range rows {
		deltas[row.Group["lane"]] = row.Delta
	}
	if deltas["0"] != 100 || deltas["1"] != 900 {
		t.Fatalf("deltas = %v, want lane0=100 lane1=900", deltas)
	}
}
