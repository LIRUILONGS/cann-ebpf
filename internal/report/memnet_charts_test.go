package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cann-ebpf/internal/metrics"
)

// writeMemnetFixture builds a metrics.jsonl shaped like a real --memory
// --network run: counters, gauges, histograms, per-device HBM lines and the
// probe-health bookkeeping series. Every one of the 16 plan charts has a metric
// behind it here, so a regression that drops a chart from the projection shows
// up as a missing Seq.
func writeMemnetFixture(t *testing.T) *MetricsData {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "metrics.jsonl")
	var lines []string
	now := int64(1_700_000_000) * 1_000_000_000
	for i := 0; i < 4; i++ {
		ts := now + int64(i)*int64(1e9)
		add := func(source, name, kind, unit string, value float64, labels map[string]string) {
			point := metrics.Point{
				Schema: metrics.SchemaV1, MonoNS: ts, WallNS: ts, Source: source,
				Name: name, Kind: metrics.Kind(kind), Value: metrics.Float(value),
				Unit: unit, Labels: labels,
			}
			raw, err := json.Marshal(point)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			lines = append(lines, string(raw))
		}
		base := map[string]string{"pid": "all", "tid": "all", "cgroup": "all", "confidence": "probe"}
		// Histograms must be cumulative between snapshots; the projection turns a
		// pair of consecutive snapshots into a windowed percentile series.
		addHist := func(source, name, unit string, bounds []float64, countsDelta int, labels map[string]string) {
			counts := make([]int64, len(bounds))
			j := 1 + i
			if j >= len(counts) {
				j = len(counts) - 1
			}
			for k := range counts {
				counts[k] = int64(j*countsDelta*(k+1)) * int64(j)
			}
			var total int64
			for _, c := range counts {
				total += c
			}
			point := metrics.Point{
				Schema: metrics.SchemaV1, MonoNS: ts, WallNS: ts, Source: source,
				Name: name, Kind: metrics.KindHistogram, Unit: unit, Labels: labels,
				Histogram: &metrics.Histogram{Buckets: bounds, Counts: counts, Count: total, Sum: float64(total) * bounds[0]},
			}
			raw, err := json.Marshal(point)
			if err != nil {
				t.Fatalf("marshal histogram: %v", err)
			}
			lines = append(lines, string(raw))
		}
		sizeBounds := []float64{64, 256, 1024, 4096, 65536, 1048576}
		for _, kind := range []string{"h2d", "d2d"} {
			addHist("memnet-ebpf", "npu_memcpy_size_bytes", "bytes", sizeBounds, 10, map[string]string{"kind": kind})
		}
		addHist("memnet-ebpf", "npu_iova_alloc_size_bytes", "bytes", []float64{4096, 8192, 65536}, 100, base)
		addHist("memnet-ebpf", "npu_iova_alloc_latency_ns", "nanoseconds", []float64{1000, 5000, 50000}, 40, base)
		addHist("net-ebpf", "npu_tcp_send_size_bytes", "bytes", sizeBounds, 7, base)
		// The measured shape: 88% small copies, per-direction split.
		add("memnet-ebpf", "npu_memcpy_ops_total", "counter", "count", float64(1000*(i+1)), map[string]string{"kind": "h2d"})
		add("memnet-ebpf", "npu_memcpy_ops_total", "counter", "count", float64(100*(i+1)), map[string]string{"kind": "d2d"})
		add("memnet-ebpf", "npu_memcpy_small_pkg_ratio", "gauge", "ratio", 0.88, base)
		add("memnet-ebpf", "npu_iova_alloc_ops_total", "counter", "count", float64(400*(i+1)), base)
		add("memnet-ebpf", "npu_iova_slowpath_total", "counter", "count", float64(150*(i+1)), base)
		add("memnet-ebpf", "npu_iova_fastpath_total", "counter", "count", float64(250*(i+1)), base)
		add("memnet-ebpf", "npu_iova_rcache_hit_ratio", "gauge", "ratio", 0, base)
		add("memnet-ebpf", "npu_dma_map_per_memcpy", "gauge", "ratio", 0.0057, base)
		add("memnet-ebpf", "npu_hal_alloc_ops_total", "counter", "count", float64(90*(i+1)),
			map[string]string{"policy": "0", "bw": "ddr", "p2p": "1"})
		add("memnet-ebpf", "npu_acl_alloc_ops_total", "counter", "count", float64(4*(i+1)),
			map[string]string{"policy": "0"})
		add("memnet-ebpf", "npu_mem_probe_entries_total", "counter", "count", float64(5000*(i+1)),
			map[string]string{"probe": "memcpy_acl"})
		add("memnet-ebpf", "npu_mem_observability_ok", "gauge", "count", 1, map[string]string{"probe": "memcpy_acl"})
		add("npu-smi", "npu_hbm_used_ratio", "gauge", "ratio", 0.90, map[string]string{"device": "NPU-0"})
		add("npu-smi", "npu_hbm_used_ratio", "gauge", "ratio", 0.91, map[string]string{"device": "NPU-1"})
		add("npu-smi", "npu_hbm_bandwidth_util_ratio", "gauge", "ratio", 0.15, map[string]string{"device": "NPU-0"})
		add("npu-smi", "npu_hbm_bandwidth_util_ratio", "gauge", "ratio", 0.16, map[string]string{"device": "NPU-1"})
		add("npu-smi", "npu_hbm_temperature_celsius", "gauge", "celsius", 41, map[string]string{"device": "NPU-0"})
		add("npu-smi", "npu_hbm_temperature_celsius", "gauge", "celsius", 42, map[string]string{"device": "NPU-1"})
		add("net-ebpf", "npu_tcp_retrans_total", "counter", "count", float64(3*(i+1)), base)
		add("net-ebpf", "npu_tcp_loss_total", "counter", "count", float64(1*(i+1)), base)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := LoadMetrics(path, MetricsOptions{MaxSeries: 128})
	if err != nil {
		t.Fatal(err)
	}
	if !data.Available {
		t.Fatalf("fixture metrics unavailable: %s", data.Reason)
	}
	return data
}

// The memory charts must be derived from the live series. Before this was
// wired, metrics.jsonl held every memnet series and the report drew none of
// them, because the static chart catalog only knows precomputed data/*.json.
func TestBuildMemNetChartsFromLiveSeries(t *testing.T) {
	m := writeMemnetFixture(t)
	charts := buildMemNetCharts(m)
	if got := len(charts); got != 16 {
		t.Fatalf("charts = %d %v, want all 16 plan charts", got, memnetSeqs(charts))
	}
	// Charts must come out in plan order: P0 evidence first, P3 last.
	for i, chart := range charts {
		if chart.Seq != i+1 {
			t.Fatalf("chart %d has Seq %d; want plan order %v", i, chart.Seq, memnetSeqs(charts))
		}
	}
	bySeq := map[int]MemNetChart{}
	for _, chart := range charts {
		bySeq[chart.Seq] = chart
	}
	// The P0 evidence set: size mix, the rcache root cause, and the per-device
	// HBM water level.
	for _, seq := range []int{1, 3, 4, 11} {
		if _, ok := bySeq[seq]; !ok {
			t.Fatalf("chart %d missing; got seqs %v", seq, memnetSeqs(charts))
		}
	}
	if got := len(bySeq[4].Series); got != 1 {
		t.Fatalf("chart 4 series = %d, want 1", got)
	}
	if !bySeq[4].ThresholdSet || bySeq[4].Threshold != 0.90 {
		t.Fatalf("chart 4 threshold = %v/%v, want 0.90 set", bySeq[4].Threshold, bySeq[4].ThresholdSet)
	}
	// A machine-wide ratio has no distinguishing label. It is the only line the
	// chart has, so it must survive: dropping unlabeled series removed the
	// root-cause chart entirely.
	if bySeq[4].Series[0].Label != "" {
		t.Fatalf("chart 4 label = %q, want the aggregate line", bySeq[4].Series[0].Label)
	}
	// Per-device HBM must become two lines in ONE chart, not two charts.
	if got := len(bySeq[11].Series); got != 2 {
		t.Fatalf("chart 11 series = %d, want 2 (NPU-0, NPU-1)", got)
	}
	if bySeq[11].Series[0].Label != "NPU-0" || bySeq[11].Series[1].Label != "NPU-1" {
		t.Fatalf("chart 11 labels = %q,%q", bySeq[11].Series[0].Label, bySeq[11].Series[1].Label)
	}
	// The slow/fast split is one chart with both lines, so the ratio is readable.
	if got := len(bySeq[3].Series); got != 2 {
		t.Fatalf("chart 3 series = %d, want 2 (slowpath, fastpath)", got)
	}
}

func memnetSeqs(charts []MemNetChart) []int {
	out := make([]int, 0, len(charts))
	for _, chart := range charts {
		out = append(out, chart.Seq)
	}
	return out
}

// A run without --memory must produce zero charts rather than empty frames.
func TestBuildMemNetChartsAbsentWithoutMemorySeries(t *testing.T) {
	m := &MetricsData{
		Available: true,
		Series: []MetricSeries{
			{Name: "proc_rss_bytes", Kind: "gauge", Source: "proc", V: []float64{1, 2}, T: []float64{0, 1}},
		},
	}
	if charts := buildMemNetCharts(m); len(charts) != 0 {
		t.Fatalf("charts = %v, want none", memnetSeqs(charts))
	}
	if charts := buildMemNetCharts(nil); len(charts) != 0 {
		t.Fatal("nil metrics must yield no charts")
	}
}

// A chart whose metric series exist but carry no points must not be drawn: an
// empty axis is indistinguishable from a measured zero.
func TestBuildMemNetChartsSkipsEmptySeries(t *testing.T) {
	m := &MetricsData{
		Available: true,
		Series: []MetricSeries{
			{Name: "npu_iova_rcache_hit_ratio", Kind: "gauge", Source: "memnet-ebpf", Unit: "ratio"},
		},
	}
	if charts := buildMemNetCharts(m); len(charts) != 0 {
		t.Fatalf("charts = %v, want none for a point-less series", memnetSeqs(charts))
	}
}

// Per-device lines must sort numerically so NPU-2 precedes NPU-10.
func TestMemNetLabelRankSortsNumerically(t *testing.T) {
	order := []string{"NPU-10", "NPU-2", "NPU-0", "NPU-1"}
	ranked := memnetOrderSeries([]MemNetSeries{
		{Label: order[0]}, {Label: order[1]}, {Label: order[2]}, {Label: order[3]},
	}, "line")
	want := []string{"NPU-0", "NPU-1", "NPU-2", "NPU-10"}
	for i := range want {
		if ranked[i].Label != want[i] {
			t.Fatalf("order = %v, want %v", labels(ranked), want)
		}
	}
}

func labels(series []MemNetSeries) []string {
	out := make([]string, 0, len(series))
	for _, s := range series {
		out = append(out, s.Label)
	}
	return out
}

// BuildWithMetrics must carry the charts into the report payload, and Render
// must contain the section the template uses to show them.
func TestBuildWithMetricsIncludesMemNetCharts(t *testing.T) {
	m := writeMemnetFixture(t)
	data, err := BuildWithMetrics(nil, m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(data.MemNetCharts) == 0 {
		t.Fatal("Data.MemNetCharts is empty")
	}
	html, err := Render(data)
	if err != nil {
		t.Fatal(err)
	}
	text := string(html)
	for _, want := range []string{`id="memnet"`, `id="gridMemNet"`, `memnet_charts`} {
		if !strings.Contains(text, want) {
			t.Fatalf("rendered report missing %q", want)
		}
	}
}

// The probe-health metrics are emitted once per probe, distinguished only by the
// "probe" label. Dropping it from the series label drew 46 anonymous lines in
// figure 15, which cannot be attributed to any probe.
func TestMemNetSeriesLabelKeepsProbe(t *testing.T) {
	got := memNetSeriesLabel(MetricSeries{
		Name:   "npu_mem_probe_entries_total",
		Labels: map[string]string{"probe": "alloc_acl", "confidence": "probe", "tid": "all"},
	})
	if got != "probe=alloc_acl" {
		t.Fatalf("label = %q, want probe=alloc_acl", got)
	}
	// Two different probes must not collapse to the same label.
	a := memNetSeriesLabel(MetricSeries{Labels: map[string]string{"probe": "memcpy_acl"}})
	b := memNetSeriesLabel(MetricSeries{Labels: map[string]string{"probe": "hal_alloc"}})
	if a == b {
		t.Fatalf("distinct probes collapsed to %q", a)
	}
}

// A real --memory --network --npu-smi-ext capture produced 604 eligible series.
// The 256 default truncated 348 of them and three charts silently disappeared
// (memcpy size mix, IOVA alloc size, TCP size), because those charts are
// projected from series that the truncation removed. The CLI default must stay
// above a realistic capture's series count.
func TestMemNetChartSeriesSurviveRealisticCapture(t *testing.T) {
	m := writeMemnetFixture(t)
	// Simulate a capture whose series count exceeds the old 256 ceiling by
	// padding with unrelated series.
	padding := make([]MetricSeries, 0, 700)
	for i := 0; i < 700; i++ {
		padding = append(padding, MetricSeries{
			Name: "unrelated_series_" + padInt(i), Kind: "gauge", Source: "proc",
			V: []float64{1}, T: []float64{0},
		})
	}
	m.Series = append(m.Series, padding...)
	charts := buildMemNetCharts(m)
	if len(charts) != 16 {
		t.Fatalf("charts = %d (%v) with %d series, want all 16", len(charts), memnetSeqs(charts), len(m.Series))
	}
}

// The memnet chart section lives in the landing-page script block, which has
// DATA in scope but NOT D. D is a local alias declared inside two other blocks
// (the transform block and the site shell). Using it here threw
// "ReferenceError: D is not defined" from inside init(), which aborted init()
// and left the ENTIRE report blank -- every chart, not just this section.
//
// Guard the two things that matter: the section reads the injected DATA global,
// and it never dereferences the out-of-scope D.
func TestMemNetSectionReadsDataNotOutOfScopeD(t *testing.T) {
	m := writeMemnetFixture(t)
	data, err := BuildWithMetrics(nil, m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(data.MemNetCharts) == 0 {
		t.Fatal("fixture produced no memnet charts")
	}
	html, err := Render(data)
	if err != nil {
		t.Fatal(err)
	}
	text := string(html)

	start := strings.Index(text, "function buildMemNetSection()")
	if start < 0 {
		t.Fatal("buildMemNetSection not found in rendered report")
	}
	end := strings.Index(text[start:], "function memNetOption")
	if end < 0 {
		t.Fatal("memNetOption not found after buildMemNetSection")
	}
	body := text[start : start+end]

	if !strings.Contains(body, "DATA") {
		t.Fatal("buildMemNetSection must read the injected DATA global")
	}
	// Bare D, D followed by member access, or a D guard: all are out of scope here.
	for _, bad := range []string{"(D &&", "(D.", "D.memnet_charts", "D ?"} {
		if strings.Contains(body, bad) {
			t.Fatalf("buildMemNetSection references out-of-scope D via %q; "+
				"this aborts init() and blanks the whole report", bad)
		}
	}
	// A typeof guard is what makes the reference safe when DATA is absent.
	if !strings.Contains(body, `typeof DATA`) {
		t.Fatal("DATA must be read behind a typeof guard so a data-less report still initialises")
	}
}

// ECharts measures its container when init() is called. Inside a `hidden`
// section that measurement is 0x0, so the chart is created but draws nothing --
// the section becomes visible and stays blank. The section must therefore be
// unhidden before the first echarts.init call in buildMemNetSection.
func TestMemNetSectionUnhidesBeforeChartInit(t *testing.T) {
	m := writeMemnetFixture(t)
	data, err := BuildWithMetrics(nil, m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	html, err := Render(data)
	if err != nil {
		t.Fatal(err)
	}
	text := string(html)

	start := strings.Index(text, "function buildMemNetSection()")
	if start < 0 {
		t.Fatal("buildMemNetSection not found")
	}
	end := strings.Index(text[start:], "function memNetOption")
	if end < 0 {
		t.Fatal("memNetOption not found")
	}
	body := text[start : start+end]

	unhide := strings.Index(body, "section.hidden = false")
	init := strings.Index(body, "echarts.init(")
	if unhide < 0 {
		t.Fatal("buildMemNetSection never unhides the section, so it can never be seen")
	}
	if init < 0 {
		t.Fatal("buildMemNetSection never calls echarts.init")
	}
	if unhide > init {
		t.Fatal("section.hidden = false comes after echarts.init: the chart is measured " +
			"inside a hidden section (0x0) and renders blank")
	}
	// The early return must not skip the unhide when there are charts to draw.
	if ret := strings.Index(body, "!charts.length"); ret < 0 {
		t.Fatal("expected the empty-charts early return to be guarded")
	}
}
