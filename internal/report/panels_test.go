package report

import (
	"strings"
	"testing"

	"cann-ebpf/internal/diagnose"
	"cann-ebpf/internal/runlog"
)

func int64Value(v int64) *int64 { return &v }
func int32Value(v int32) *int32 { return &v }

func memcpySpan(spanID string, start, duration int64, function string, kind int32, size int64) runlog.Span {
	span := testSpan(1, 1, start, duration, function, "memcpy", spanID)
	span.MemcpyKind = int32Value(kind)
	if size >= 0 {
		span.SizeBytes = int64Value(size)
	}
	return span
}

// A nil SizeBytes means "not captured", not "zero bytes". The call must still
// be counted and its duration reported, but it must add nothing to the byte
// total.
func TestBuildMemcpyDirectionsSkipsNilSizeBytes(t *testing.T) {
	spans := []runlog.Span{
		memcpySpan("a", 1_000_000, 1_000, "aclrtMemcpyAsync", 1, 4096),
		memcpySpan("b", 2_000_000, 2_000, "rtMemcpyAsync", 1, -1), // nil SizeBytes
		memcpySpan("c", 3_000_000, 500, "aclrtMemcpyAsync", 3, 2048),
		// Not a memcpy-family API: both pointers are nil and it must be ignored
		// even if a caller later fills SizeBytes in.
		testSpan(1, 1, 4_000_000, 900, "aclrtLaunchKernelWithHostArgs", "submit", "d"),
	}
	// A memcpy-family span without a kind cannot be assigned a direction.
	noKind := memcpySpan("e", 5_000_000, 700, "aclrtMemcpyAsync", 1, 8192)
	noKind.MemcpyKind = nil
	spans = append(spans, noKind)

	rows := buildMemcpyDirections(spans)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want H2D and D2D only", rows)
	}
	h2d, d2d := rows[0], rows[1]
	if h2d.Direction != "H2D" || h2d.Count != 2 {
		t.Fatalf("H2D = %+v", h2d)
	}
	// 4096 only: the nil size on span b must not be folded in as a zero or as
	// the 8192 from the kind-less span.
	if h2d.Bytes != 4096 {
		t.Fatalf("H2D bytes = %d, want 4096 (nil SizeBytes must not count)", h2d.Bytes)
	}
	if h2d.DurationMS != 0.003 {
		t.Fatalf("H2D duration = %v ms, want 0.003", h2d.DurationMS)
	}
	if d2d.Direction != "D2D" || d2d.Count != 1 || d2d.Bytes != 2048 {
		t.Fatalf("D2D = %+v", d2d)
	}
	if got := buildMemcpyDirections(nil); got != nil {
		t.Fatalf("no memcpy spans should yield nil, got %+v", got)
	}
}

func TestBuildHccsResetsAggregatesByDevice(t *testing.T) {
	m := &MetricsData{
		Available: true,
		Series: []MetricSeries{
			// The collector writes value=1 for every detected reset, so a
			// series' event count is the sum of its observed values.
			{
				Name:   "npu_hccs_counter_reset_total",
				Labels: map[string]string{"device": "NPU-3", "lane": "2", "metric": "npu_hccs_tx_bytes_total"},
				V:      []float64{1, 1},
			},
			{
				Name:   "npu_hccs_counter_reset_total",
				Labels: map[string]string{"device": "NPU-3", "lane": "5", "metric": "npu_hccs_rx_packets_total"},
				V:      []float64{1},
			},
			{
				Name:   "npu_hccs_counter_reset_total",
				Labels: map[string]string{"device": "NPU-1", "lane": "0", "metric": "npu_hccs_tx_bytes_total"},
				V:      []float64{1},
			},
			{
				Name:   "npu_hccs_tx_bytes_total",
				Labels: map[string]string{"device": "NPU-9"},
				V:      []float64{5, 6},
			},
		},
	}
	rows := buildHccsResets(m)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Device != "NPU-3" || rows[0].Count != 3 {
		t.Fatalf("top row = %+v, want NPU-3 count 3", rows[0])
	}
	if rows[1].Device != "NPU-1" || rows[1].Count != 1 {
		t.Fatalf("second row = %+v", rows[1])
	}
	if got := buildHccsResets(nil); got != nil {
		t.Fatalf("nil metrics should yield nil, got %+v", got)
	}
}

func TestBuildDriverDoorbellsComputesRateRatio(t *testing.T) {
	m := &MetricsData{
		Available: true,
		Series: []MetricSeries{
			{
				Name:   "npu_task_doorbell_total",
				Labels: map[string]string{"handler": "devdrv_set_sq_doorbell"},
				T:      []float64{0, 1000, 2000},
				V:      []float64{0, 100, 200},
			},
			{
				Name:   "npu_task_doorbell_total",
				Labels: map[string]string{"handler": "devdrv_msg_ring_doorbell"},
				T:      []float64{0, 1000, 2000},
				V:      []float64{0, 50, 50},
			},
			{
				Name:   "npu_task_submit_total",
				Labels: map[string]string{"handler": "trs_ioctl"},
				T:      []float64{0, 1000, 2000},
				V:      []float64{0, 1000, 2000},
			},
		},
	}
	rows, ratio := buildDriverDoorbells(m)
	if len(rows) != 3 {
		t.Fatalf("rows = %+v", rows)
	}
	byHandler := map[string]DriverDoorbellRow{}
	for _, row := range rows {
		byHandler[row.Handler] = row
	}
	if row := byHandler["devdrv_set_sq_doorbell"]; row.Metric != "doorbell" || row.Count != 200 || row.Rate != 100 {
		t.Fatalf("set_sq = %+v", row)
	}
	if row := byHandler["devdrv_msg_ring_doorbell"]; row.Count != 50 || row.Rate != 25 {
		t.Fatalf("msg_ring = %+v", row)
	}
	if row := byHandler["trs_ioctl"]; row.Metric != "submit" || row.Count != 2000 || row.Rate != 1000 {
		t.Fatalf("trs_ioctl = %+v", row)
	}
	// doorbell 100+25 per second, submit 1000 per second.
	if ratio != 0.125 {
		t.Fatalf("ratio = %v, want 0.125", ratio)
	}
	if rows, ratio := buildDriverDoorbells(nil); rows != nil || ratio != 0 {
		t.Fatalf("nil metrics = %+v, %v", rows, ratio)
	}
	// No submit series means the ratio is undefined, not +Inf.
	doorbellOnly := &MetricsData{Series: []MetricSeries{{
		Name:   "npu_task_doorbell_total",
		Labels: map[string]string{"handler": "devdrv_set_sq_doorbell"},
		T:      []float64{0, 1000},
		V:      []float64{0, 10},
	}}}
	if _, ratio := buildDriverDoorbells(doorbellOnly); ratio != 0 {
		t.Fatalf("ratio without submit = %v, want 0", ratio)
	}
}

func TestBuildPopulatesMemcpyDirections(t *testing.T) {
	spans := []runlog.Span{
		memcpySpan("a", 1_000_000, 1_000, "aclrtMemcpyAsync", 0, 512),
		memcpySpan("b", 2_000_000, 1_000, "rtMemcpyAsync", 2, 1024),
	}
	data, err := Build(&diagnose.Input{Path: "test-run", Spans: spans}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(data.MemcpyDirections) != 2 {
		t.Fatalf("memcpy directions = %+v", data.MemcpyDirections)
	}
	if data.MemcpyDirections[0].Direction != "H2H" || data.MemcpyDirections[1].Direction != "D2H" {
		t.Fatalf("directions = %+v", data.MemcpyDirections)
	}
}

func TestBuildWithMetricsPopulatesMetricPanels(t *testing.T) {
	m := &MetricsData{
		Available: true,
		StartNS:   1,
		EndNS:     3_000_000_000,
		Series: []MetricSeries{
			{
				Name:   "npu_hccs_counter_reset_total",
				Labels: map[string]string{"device": "NPU-3", "lane": "2", "metric": "npu_hccs_tx_bytes_total"},
				V:      []float64{1, 1},
			},
			{
				Name:   "npu_task_doorbell_total",
				Labels: map[string]string{"handler": "devdrv_set_sq_doorbell"},
				T:      []float64{0, 1000},
				V:      []float64{0, 10},
			},
			{
				Name:   "npu_task_submit_total",
				Labels: map[string]string{"handler": "trs_ioctl"},
				T:      []float64{0, 1000},
				V:      []float64{0, 20},
			},
		},
	}
	data, err := BuildWithMetrics(nil, m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(data.HccsResets) != 1 || data.HccsResets[0].Count != 2 {
		t.Fatalf("hccs resets = %+v", data.HccsResets)
	}
	if len(data.DriverDoorbells) != 2 {
		t.Fatalf("doorbell rows = %+v", data.DriverDoorbells)
	}
	if data.DriverDoorbellRatio != 0.5 {
		t.Fatalf("ratio = %v, want 0.5", data.DriverDoorbellRatio)
	}
}

func TestRenderIncludesNewPanelContainersAndValues(t *testing.T) {
	data := Data{
		Schema: SchemaV1,
		Title:  "t",
		MemcpyDirections: []MemcpyDirectionRow{
			{Direction: "H2D", Count: 2, Bytes: 4096, DurationMS: 0.003},
		},
		HccsResets: []HccsResetRow{
			{Device: "NPU-3", Count: 7},
		},
		DriverDoorbells: []DriverDoorbellRow{
			{Metric: "doorbell", Handler: "devdrv_set_sq_doorbell", Count: 200, Rate: 100},
			{Metric: "submit", Handler: "trs_ioctl", Count: 2000, Rate: 1000},
		},
		DriverDoorbellRatio: 0.1,
	}
	html, err := Render(data)
	if err != nil {
		t.Fatal(err)
	}
	text := string(html)
	for _, want := range []string{
		`id="s-memcpy"`,
		`id="s-hccs"`,
		`id="s-doorbell"`,
		`id="memcpyTable"`,
		`id="hccsTable"`,
		`id="doorbellTable"`,
		`"memcpy_directions":[`,
		`"hccs_resets":[`,
		`"driver_doorbells":[`,
		`"bytes":4096`,
		`"driver_doorbell_ratio":0.1`,
		"H2D",
		"NPU-3",
		"devdrv_set_sq_doorbell",
		"trs_ioctl",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report missing %q", want)
		}
	}
}

func TestRenderOmitsNewPanelsWhenEmpty(t *testing.T) {
	html, err := Render(Data{Schema: SchemaV1, Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	text := string(html)
	for _, want := range []string{
		`"memcpy_directions":[`,
		`"hccs_resets":[`,
		`"driver_doorbells":[`,
		`"driver_doorbell_ratio":`,
	} {
		if strings.Contains(text, want) {
			t.Errorf("empty data should not serialize %q", want)
		}
	}
}
