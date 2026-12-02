package report

import (
	"strings"
	"testing"

	"cann-ebpf/internal/diagnose"
	"cann-ebpf/internal/ops"
)

// markdownFullData builds one Data value that exercises every Markdown section
// without touching the filesystem.
func markdownFullData() Data {
	stats := []MetricStat{
		// device: one stat per semantic bucket
		{Name: "npu_aicore_utilization", Source: "dcmi", Unit: "%", Points: 12, Min: 10, Mean: 42.5, P95: 80, Max: 91},
		{Name: "npu_hbm_used", Source: "dcmi", Unit: "MB", Points: 12, Min: 100, Mean: 200, P95: 300, Max: 400},
		{Name: "npu_ecc_error_count", Source: "npu-smi", Unit: "count", Points: 12, Min: 0, Mean: 0, P95: 0, Max: 1},
		{Name: "npu_temperature", Source: "dcmi", Unit: "C", Points: 12, Min: 30, Mean: 40.5, P95: 48, Max: 51},
		// driver
		{Name: "npu_ioctl_duration", Source: "driver-ebpf", Unit: "ns", Points: 8, Min: 10, Mean: 20, P95: 30, Max: 40},
		// memnet
		{Name: "npu_tcp_retrans_total", Source: "net-ebpf", Unit: "count", Points: 8, Min: 0, Mean: 2, P95: 5, Max: 9},
		{Name: "npu_iova_alloc_latency_ns", Source: "memnet-ebpf", Unit: "ns", Points: 8, Min: 1, Mean: 2, P95: 3, Max: 4},
		// runtime
		{Name: "proc_cpu_usage", Source: "proc", Unit: "%", Points: 8, Min: 1, Mean: 2, P95: 3, Max: 4},
		{Name: "system_load1", Source: "system", Unit: "", Points: 8, Min: 0.1, Mean: 0.2, P95: 0.3, Max: 0.4},
		{Name: "orinfer_requests_running", Source: "prometheus:orinfer", Unit: "count", Points: 8, Min: 0, Mean: 1, P95: 2, Max: 3},
	}

	return Data{
		Schema:      SchemaV1,
		GeneratedAt: "2026-12-02T10:00:00Z",
		Input:       "/data/run",
		Title:       "测试性能报告",
		Run: RunInfo{
			RunID:       "run-1",
			Profile:     "full",
			ToolVersion: "9.9.9",
			TargetPIDs:  []int{100, 200},
		},
		Window: Window{DurationMS: 1000},
		Verdicts: []diagnose.Verdict{
			{
				Verdict:    "host_lock_contention",
				Reason:     "锁竞争导致同步变慢",
				Confidence: 0.8,
				Evidence:   []string{"p95_ms=12.5", "slow=3"},
			},
		},
		Summary: Summary{
			Spans: 100, PIDs: 2, TIDs: 3, TotalMS: 250,
			P50MS: 1.5, P95MS: 8, P99MS: 12, MaxMS: 20,
			SlowSpans: 4, SlowThresholdMS: 1, DroppedEvents: 7,
		},
		Functions: []FunctionRow{
			{Function: "aclrtSynchronizeStream", Category: "sync", Count: 40, TotalMS: 100, P50MS: 1, P95MS: 8, MaxMS: 20},
			{Function: "cudaMemcpy", Category: "memcpy", Count: 60, TotalMS: 150, P50MS: 2, P95MS: 6, MaxMS: 9},
		},
		Categories: []CategoryRow{
			{Category: "sync", Count: 40, TotalMS: 100, SpanPct: 40},
			{Category: "memcpy", Count: 60, TotalMS: 150, SpanPct: 60},
		},
		Spans: []SpanPoint{
			{Function: "aclrtSynchronizeStream", OffCPUMS: 30},
			{Function: "aclrtSynchronizeStream", OffCPUMS: 10},
			{Function: "cudaMemcpy", OffCPUMS: 5},
		},
		CDF: []CDFPoint{
			{P: 0, D: 0}, {P: 50, D: 1.5}, {P: 90, D: 5}, {P: 95, D: 8}, {P: 99, D: 12}, {P: 100, D: 20},
		},
		Heatmap: HeatmapData{Dim: "tid", BucketMS: 10, Columns: 100, Rows: []HeatRow{{Label: "TID 1"}}},
		ViewsV2: ReportViewsV2{
			OffCPU: OffCPUData{
				Status:        ViewStatus{Available: true, Reason: "", Source: "spans"},
				Mode:          "aggregate",
				Rows:          []OffCPURow{{Lane: "1:2", OnCPUMS: 50, OffCPUMS: 40, FutexMS: 5}},
				TotalOffCPUMS: 40,
				TotalFutexMS:  5,
			},
		},
		Flamegraph: &FlamegraphData{
			Status: FlamegraphStatus{Available: true, Source: "stacks.folded"},
			Meta:   FlamegraphMeta{Samples: 1000, UniqueStacks: 42},
			TopNPU: []FlamegraphTopNPU{
				{Name: "npu_submit", Module: "drv", Samples: 500, Self: 100, SelfPct: 10, Category: "npu"},
			},
			Categories: []FlamegraphCategory{{Name: "npu", Samples: 500, Pct: 50}},
		},
		Metrics: &MetricsData{
			Available: true,
			Sources:   []string{"dcmi", "driver-ebpf", "memnet-ebpf", "net-ebpf", "proc", "system", "prometheus:orinfer"},
			Stats:     stats,
		},
		OpsTrace: &OpsTrace{
			Source:      "msprof.json",
			TotalEvents: 20,
			WindowS:     2,
			ByName: []ops.NameRow{
				{Name: "MatMul", Count: 10, SumDurMS: 5, PerSecond: 5, SharePct: 50},
				{Name: "Add", Count: 10, SumDurMS: 2, PerSecond: 5, SharePct: 20},
			},
		},
		Groups: nil,
	}
}

func markdownHeadings(out string) []string {
	var headings []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "## ") {
			headings = append(headings, strings.TrimSpace(strings.TrimPrefix(line, "## ")))
		}
	}
	return headings
}

func TestMarkdownFullDocument(t *testing.T) {
	out, err := RenderMarkdown(markdownFullData())
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	doc := string(out)

	if !strings.HasPrefix(doc, "# 测试性能报告\n") {
		t.Errorf("document does not start with the title, got:\n%s", firstLines(doc, 3))
	}
	for _, want := range []string{
		"schema：`cann.report.html.v1`",
		"generated_at：`2026-12-02T10:00:00Z`",
		"input：`/data/run`",
		"run_id：`run-1`",
		"profile：`full`",
		"tool_version：`9.9.9`",
		"window（duration_ms）：`1000.0 ms`",
		"target PIDs：`100, 200`",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("metadata line missing %q", want)
		}
	}

	wantSections := []string{
		"判定与证据",
		"概览",
		"主机侧 CANN 调用",
		"阻塞与调度",
		"内核栈",
		"设备与链路",
		"驱动层",
		"内存与网络",
		"进程与主机",
		"算子级",
		"不可用项",
		"怎么看",
	}
	got := markdownHeadings(doc)
	if len(got) != len(wantSections) {
		t.Fatalf("got %d level-2 headings %v, want %d %v", len(got), got, len(wantSections), wantSections)
	}
	for i := range wantSections {
		if got[i] != wantSections[i] {
			t.Errorf("heading %d = %q, want %q (order must be stable)", i, got[i], wantSections[i])
		}
	}

	// The verdict row must carry both the conclusion and its key/value evidence.
	if !strings.Contains(doc, "| host_lock_contention | 锁竞争导致同步变慢 | p95_ms=12.5；slow=3 | 0.80 |") {
		t.Errorf("verdict/evidence row not rendered as expected:\n%s", extractTable(doc, "## 判定与证据"))
	}

	// Sub-tables of the host section.
	for _, want := range []string{"### 类别占比", "### 延迟分位", "| p50 | 1.50 |", "| p90 | 5.00 |", "| p99 | 12.00 |", "| 最大 | 20.00 |"} {
		if !strings.Contains(doc, want) {
			t.Errorf("host section missing %q", want)
		}
	}
	if !strings.Contains(doc, "热图按 `tid` 维度聚合") {
		t.Error("heatmap paragraph missing")
	}

	// Metric sections must carry the stat values, grouped by source.
	for _, want := range []string{"npu_aicore_utilization", "npu_ioctl_duration", "npu_tcp_retrans_total", "proc_cpu_usage", "npu_ecc_error_count"} {
		if !strings.Contains(doc, want) {
			t.Errorf("metric table missing %q", want)
		}
	}
	if !strings.Contains(doc, "| MatMul | 10 | 5.00 | 5.00 | 50.00% |") {
		t.Errorf("ops table not rendered as expected:\n%s", extractTable(doc, "## 算子级"))
	}

	// No reasons were configured, so the unavailable section says so.
	if !strings.Contains(doc, "## 不可用项\n\n无。\n") {
		t.Error("expected 不可用项 to read 无。")
	}

	// No asset: no image and no bottom note.
	if strings.Contains(doc, "![") {
		t.Error("unexpected image line without an asset")
	}
	if strings.Contains(doc, "图表导出不可用") {
		t.Error("unexpected asset note without a reason")
	}
}

func TestMarkdownCategoryFilter(t *testing.T) {
	d := markdownFullData()
	d.Groups = []string{"device"}
	d.Functions = []FunctionRow{{Function: "aclrtSynchronizeStream", Category: "sync", Count: 1}}

	out, err := RenderMarkdown(d)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	doc := string(out)

	if !strings.Contains(doc, "## 设备与链路") {
		t.Error("device export is missing 设备与链路")
	}
	for _, hidden := range []string{"## 主机侧 CANN 调用", "## 内核栈", "## 驱动层", "## 内存与网络", "## 进程与主机", "## 算子级", "## 判定与证据"} {
		if strings.Contains(doc, hidden) {
			t.Errorf("device export must not contain %q", hidden)
		}
	}
	if strings.Contains(doc, "aclrtSynchronizeStream") {
		t.Error("device export must not render host functions")
	}
	// It must still read as a complete document.
	for _, want := range []string{"# 测试性能报告", "## 概览", "## 不可用项", "## 怎么看"} {
		if !strings.Contains(doc, want) {
			t.Errorf("device export missing document-level section %q", want)
		}
	}
}

func TestMarkdownEmptyData(t *testing.T) {
	for _, d := range []Data{{}, {Groups: []string{"device"}}} {
		out, err := RenderMarkdown(d)
		if err != nil {
			t.Fatalf("RenderMarkdown(%+v): %v", d, err)
		}
		doc := string(out)
		if !strings.HasPrefix(doc, "# "+mdkDefaultTitle+"\n") {
			t.Errorf("empty document missing default title, got %q", firstLines(doc, 1))
		}
		if !strings.Contains(doc, "## 怎么看") {
			t.Error("empty document must still contain 怎么看")
		}
		if strings.Contains(doc, "## 概览") {
			t.Error("empty document must not print a zero-filled overview")
		}
	}
}

func TestMarkdownEscapesPipeInMetricName(t *testing.T) {
	d := Data{
		Title: "管道测试",
		Metrics: &MetricsData{
			Available: true,
			Stats: []MetricStat{{
				Name: "npu|util", Source: "dcmi", Unit: "%",
				Points: 3, Min: 1, Mean: 2, P95: 3, Max: 4,
			}},
		},
	}
	out, err := RenderMarkdown(d)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	doc := string(out)
	if !strings.Contains(doc, `npu\|util`) {
		t.Errorf("metric name pipe was not escaped:\n%s", extractTable(doc, "## 设备与链路"))
	}
	if strings.Contains(doc, "| npu|util |") {
		t.Error("raw pipe leaked into the table cell")
	}
	var row string
	for _, line := range strings.Split(doc, "\n") {
		if strings.Contains(line, `npu\|util`) {
			row = line
			break
		}
	}
	if row == "" {
		t.Fatal("metric row not found")
	}
	// 8 columns now (a terminal sparkline column was added).
	if got, want := countUnescapedPipes(row), 9; got != want {
		t.Errorf("escaped row has %d unescaped pipes, want %d (8 columns): %q", got, want, row)
	}
}

func TestMarkdownAsset(t *testing.T) {
	out, err := RenderMarkdownWithAsset(markdownFullData(), AssetRef{OK: true, Path: "assets/device.png"})
	if err != nil {
		t.Fatalf("RenderMarkdownWithAsset: %v", err)
	}
	doc := string(out)
	image := "![测试性能报告](assets/device.png)"
	if !strings.Contains(doc, image) {
		t.Errorf("missing image line %q", image)
	}
	if strings.Index(doc, image) > strings.Index(doc, "## 判定与证据") {
		t.Error("image line must come before the sections")
	}
	if strings.Contains(doc, "图表导出不可用") {
		t.Error("asset note must not appear when the asset is OK")
	}

	out, err = RenderMarkdownWithAsset(markdownFullData(), AssetRef{OK: false, Reason: "无截图权限"})
	if err != nil {
		t.Fatalf("RenderMarkdownWithAsset: %v", err)
	}
	doc = string(out)
	if !strings.Contains(doc, "> 图表导出不可用：无截图权限") {
		t.Error("missing bottom asset note")
	}
	if strings.Contains(doc, "![") {
		t.Error("image line must not appear when the asset is unavailable")
	}
	trimmed := strings.TrimRight(doc, "\n")
	if !strings.HasSuffix(trimmed, "> 图表导出不可用：无截图权限") {
		t.Error("asset note must be the very last line")
	}
}

func TestMarkdownUnavailableReasons(t *testing.T) {
	d := markdownFullData()
	d.Flamegraph = &FlamegraphData{
		Status: FlamegraphStatus{Available: false, Reason: "stacks.folded 不存在"},
	}
	d.Metrics.Reason = "no metrics points"

	out, err := RenderMarkdown(d)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	doc := string(out)
	if !strings.Contains(doc, "| 内核栈 | stacks.folded 不存在 |") {
		t.Errorf("flamegraph reason missing:\n%s", extractTable(doc, "## 不可用项"))
	}
	if !strings.Contains(doc, "| 指标 | no metrics points |") {
		t.Errorf("metrics reason missing:\n%s", extractTable(doc, "## 不可用项"))
	}
}

func TestMarkdownDeterministic(t *testing.T) {
	d := markdownFullData()
	first, err := RenderMarkdown(d)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	second, err := RenderMarkdown(d)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	if string(first) != string(second) {
		t.Error("RenderMarkdown is not deterministic across calls")
	}
}

// --- helpers -----------------------------------------------------------------

func firstLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "\n")
}

// extractTable returns the text between heading and the next heading, which is
// enough context for a failing table assertion.
func extractTable(doc, heading string) string {
	idx := strings.Index(doc, heading)
	if idx < 0 {
		return "(section not found)"
	}
	rest := doc[idx+len(heading):]
	if next := strings.Index(rest, "\n## "); next >= 0 {
		rest = rest[:next]
	}
	return rest
}

// countUnescapedPipes counts table separators, ignoring escaped pipes.
func countUnescapedPipes(line string) int {
	count := 0
	for i := 0; i < len(line); i++ {
		if line[i] != '|' {
			continue
		}
		if i > 0 && line[i-1] == '\\' {
			continue
		}
		count++
	}
	return count
}
