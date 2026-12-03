package report

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"cann-ebpf/internal/ops"
)

// Markdown rendering contract for category exports.
//
// The HTML report is for reading on screen; the Markdown report is for pasting
// into a ticket, a PR description or an IM thread. It must therefore be
// self-contained text: tables and numbers, no JavaScript, and no chart that
// only exists as a canvas.

// AssetRef points at an image that the Markdown report should embed (the
// full-page render of the same category). When OK is false the report is text
// only and says why at the bottom.
type AssetRef struct {
	Path   string // relative path from the .md file, e.g. "assets/device.png"
	OK     bool
	Reason string // why there is no image
}

const (
	mdkNA           = "—"
	mdkDefaultTitle = "CANN eBPF 性能报告"
	// Aliases of the shared caps in limits.go; keep the local names so the
	// writing code reads naturally.
	mdkFunctionLimit  = DefaultTopN
	mdkRuntimeLimit   = DefaultRuntimeMetricLimit
	mdkStackTopLimit  = DefaultStackTopN
	mdkOffCPUTopLimit = DefaultOffCPUTopN
	mdkOpsTopLimit    = DefaultOpsTopN
)

// RenderMarkdown renders the report document as Markdown. Sections whose data
// is absent are skipped, and a section that was filtered out by category is not
// mentioned at all, so a single-category export reads as a complete document.
func RenderMarkdown(d Data) ([]byte, error) {
	return RenderMarkdownWithAsset(d, AssetRef{})
}

// RenderMarkdownWithAsset is RenderMarkdown plus an optional overview image.
func RenderMarkdownWithAsset(d Data, asset AssetRef) ([]byte, error) {
	var b strings.Builder
	writeMDTitle(&b, d, asset)
	if mdkSectionVisible(d.Groups, "guide") {
		writeMDVerdicts(&b, d)
	}
	writeMDOverview(&b, d)
	if mdkSectionVisible(d.Groups, "host") {
		writeMDHost(&b, d)
		writeMDBlocking(&b, d)
	}
	if mdkSectionVisible(d.Groups, "s-probestats") || mdkSectionVisible(d.Groups, "s-memcpy") ||
		mdkSectionVisible(d.Groups, "s-doorbell") {
		writeMDSubmit(&b, d)
	}
	if mdkSectionVisible(d.Groups, "flame") {
		writeMDStacks(&b, d)
	}
	if mdkSectionVisible(d.Groups, "device") {
		writeMDDevice(&b, d)
	}
	if mdkSectionVisible(d.Groups, "driver") {
		writeMDDriver(&b, d)
	}
	if mdkSectionVisible(d.Groups, "memnet") {
		writeMDMemNet(&b, d)
	}
	if mdkSectionVisible(d.Groups, "runtime") {
		writeMDRuntime(&b, d)
	}
	if mdkSectionVisible(d.Groups, "s-ops") {
		writeMDOps(&b, d)
	}
	writeMDUnavailable(&b, d)
	writeMDHowToRead(&b, d)
	if !asset.OK && strings.TrimSpace(asset.Reason) != "" {
		fmt.Fprintf(&b, "> 图表导出不可用：%s\n", mdkOneLine(asset.Reason))
	}
	return []byte(b.String()), nil
}

// mdkSectionVisible reports whether a canonical report section is included by
// the selected observation categories. An empty Groups means "no filter", and
// the mapping itself is owned by groups.go (hiddenSections), never duplicated
// here.
func mdkSectionVisible(groups []string, section string) bool {
	if len(groups) == 0 {
		return true
	}
	for _, hidden := range hiddenSections(groups) {
		if hidden == section {
			return false
		}
	}
	return true
}

// mdkMetricSectionVisible is true when at least one metrics-backed section is
// selected, so an export that hides every metric category does not report the
// global Metrics.Reason.
func mdkMetricSectionVisible(groups []string) bool {
	return mdkSectionVisible(groups, "device") ||
		mdkSectionVisible(groups, "driver") ||
		mdkSectionVisible(groups, "memnet") ||
		mdkSectionVisible(groups, "runtime")
}

// --- document head -----------------------------------------------------------

func writeMDTitle(b *strings.Builder, d Data, asset AssetRef) {
	title := strings.TrimSpace(d.Title)
	if title == "" {
		title = mdkDefaultTitle
	}
	fmt.Fprintf(b, "# %s\n\n", mdkOneLine(title))

	window := mdkNA
	if d.Window.DurationMS > 0 {
		window = "`" + mdkNumber(d.Window.DurationMS) + " ms`"
	}
	parts := []string{
		"schema：" + mdkVal(d.Schema),
		"generated_at：" + mdkVal(d.GeneratedAt),
		"input：" + mdkVal(d.Input),
		"run_id：" + mdkVal(d.Run.RunID),
		"profile：" + mdkVal(d.Run.Profile),
		"tool_version：" + mdkVal(d.Run.ToolVersion),
		"window（duration_ms）：" + window,
	}
	if len(d.Run.TargetPIDs) > 0 {
		parts = append(parts, "target PIDs："+"`"+mdkJoinInts(d.Run.TargetPIDs)+"`")
	}
	fmt.Fprintf(b, "- %s\n\n", strings.Join(parts, " ｜ "))

	if asset.OK {
		fmt.Fprintf(b, "![%s](%s)\n\n", mdkAlt(title), asset.Path)
	}
}

// --- 判定与证据 ---------------------------------------------------------------

func writeMDVerdicts(b *strings.Builder, d Data) {
	if len(d.Verdicts) == 0 {
		return
	}
	b.WriteString("## 判定与证据\n\n")
	b.WriteString("| 判定 | 结论 | 证据 | 置信度 |\n")
	b.WriteString("|---|---|---|---:|\n")
	for _, v := range d.Verdicts {
		fmt.Fprintf(b, "| %s | %s | %s | %.2f |\n",
			mdkCell(v.Verdict),
			mdkCell(v.Reason),
			mdkCell(strings.Join(v.Evidence, "；")),
			v.Confidence,
		)
	}
	b.WriteString("\n")
}

// --- 概览 ---------------------------------------------------------------------

func writeMDOverview(b *strings.Builder, d Data) {
	// Without any span, the Summary fields are not measurements but zero values;
	// printing them would fabricate "0 spans". Skip the section instead.
	if d.Summary.Spans <= 0 {
		return
	}
	s := d.Summary
	b.WriteString("## 概览\n\n")
	b.WriteString("| 指标 | 数值 |\n")
	b.WriteString("|---|---:|\n")
	fmt.Fprintf(b, "| span 总数 | %s |\n", mdkInt(s.Spans))
	fmt.Fprintf(b, "| PID 数 | %s |\n", mdkInt(s.PIDs))
	fmt.Fprintf(b, "| TID 数 | %s |\n", mdkInt(s.TIDs))
	fmt.Fprintf(b, "| 总耗时（ms） | %s |\n", mdkNumber(s.TotalMS))
	fmt.Fprintf(b, "| p50（ms） | %s |\n", mdkNumber(s.P50MS))
	fmt.Fprintf(b, "| p95（ms） | %s |\n", mdkNumber(s.P95MS))
	fmt.Fprintf(b, "| p99（ms） | %s |\n", mdkNumber(s.P99MS))
	fmt.Fprintf(b, "| 最大（ms） | %s |\n", mdkNumber(s.MaxMS))
	fmt.Fprintf(b, "| 慢 span 数 | %s |\n", mdkInt(s.SlowSpans))
	fmt.Fprintf(b, "| 慢阈值（ms） | %s |\n", mdkNumber(s.SlowThresholdMS))
	fmt.Fprintf(b, "| dropped_events | %s |\n", mdkUint(s.DroppedEvents))
	b.WriteString("\n")
}

// --- 主机侧 CANN 调用 ----------------------------------------------------------

func writeMDHost(b *strings.Builder, d Data) {
	if len(d.Functions) == 0 {
		return
	}
	b.WriteString("## 主机侧 CANN 调用\n\n")
	rows := d.Functions
	if len(rows) > mdkFunctionLimit {
		rows = rows[:mdkFunctionLimit]
	}
	maxTotal := barScale(func() []float64 {
		vals := make([]float64, len(rows))
		for i, f := range rows {
			vals[i] = f.TotalMS
		}
		return vals
	}())
	b.WriteString("| 函数 | 类别 | 次数 | 总耗时（ms） | p50（ms） | p95（ms） | 最大（ms） | 耗时占比 |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|---|\n")
	for _, f := range rows {
		share := 0.0
		if maxTotal > 0 {
			share = f.TotalMS / maxTotal
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s | %s |\n",
			mdkCell(f.Function),
			mdkCell(f.Category),
			mdkInt(f.Count),
			mdkNumber(f.TotalMS),
			mdkNumber(f.P50MS),
			mdkNumber(f.P95MS),
			mdkNumber(f.MaxMS),
			"`"+Bar(share, 16)+"`",
		)
	}
	b.WriteString("\n")
	if len(d.Functions) > mdkFunctionLimit {
		fmt.Fprintf(b, "（仅显示前 %d 个函数）\n\n", mdkFunctionLimit)
	}

	if len(d.Categories) > 0 {
		b.WriteString("### 类别占比\n\n")
		b.WriteString("| 类别 | 次数 | 总耗时（ms） | span 占比 | 分布 |\n")
		b.WriteString("|---|---:|---:|---:|---|\n")
		for _, c := range d.Categories {
			fmt.Fprintf(b, "| %s | %s | %s | %s%% | %s |\n",
				mdkCell(c.Category),
				mdkInt(c.Count),
				mdkNumber(c.TotalMS),
				mdkNumber(c.SpanPct),
				"`"+Bar(c.SpanPct/100.0, 16)+"`",
			)
		}
		b.WriteString("\n")
	}

	if len(d.CDF) > 0 {
		b.WriteString("### 延迟分位\n\n")
		b.WriteString("| 分位 | 延迟（ms） |\n")
		b.WriteString("|---|---:|\n")
		for _, target := range []float64{50, 90, 95, 99} {
			if value, ok := mdkNearestCDF(d.CDF, target); ok {
				fmt.Fprintf(b, "| p%g | %s |\n", target, mdkNumber(value))
			}
		}
		fmt.Fprintf(b, "| 最大 | %s |\n", mdkNumber(mdkCDFMax(d.CDF)))
		b.WriteString("\n")
	}

	if len(d.Heatmap.Rows) > 0 {
		dim := strings.TrimSpace(d.Heatmap.Dim)
		if dim == "" {
			dim = "未知"
		}
		fmt.Fprintf(b,
			"热图按 `%s` 维度聚合：时间桶宽 %s ms，共 %d 行 × %d 列；Markdown 不绘制热图，分布请对照 HTML 版。\n\n",
			mdkOneLine(dim), mdkNumber(d.Heatmap.BucketMS), len(d.Heatmap.Rows), d.Heatmap.Columns)
	}
}

// --- 阻塞与调度 ---------------------------------------------------------------

func writeMDBlocking(b *strings.Builder, d Data) {
	off := d.ViewsV2.OffCPU
	if !off.Status.Available {
		return
	}
	b.WriteString("## 阻塞与调度\n\n")

	totalOff := off.TotalOffCPUMS
	onCPU := 0.0
	for _, row := range off.Rows {
		onCPU += row.OnCPUMS
	}
	if totalOff <= 0 {
		// Older payloads may not fill the pre-cap total; fall back to the rows.
		for _, row := range off.Rows {
			totalOff += row.OffCPUMS
		}
	}

	line := "- off-CPU 合计：" + mdkMS(totalOff)
	if off.TotalFutexMS > 0 {
		line += "，futex：" + mdkMS(off.TotalFutexMS)
	}
	if !off.Truncated && onCPU > 0 && totalOff > 0 {
		line += fmt.Sprintf("，占观测 host 时间 %s%%", mdkNumber(totalOff*100/(onCPU+totalOff)))
	}
	b.WriteString(line + "\n")
	if mode := strings.TrimSpace(off.Mode); mode != "" {
		fmt.Fprintf(b, "- 采样模式：`%s`\n", mdkOneLine(mode))
	}
	if off.Truncated {
		fmt.Fprintf(b, "- 明细行已截断：展示 %d 行（原始 %d 行），占比不做推算。\n", len(off.Rows), off.TotalRows)
	}
	b.WriteString("\n")

	// Off-CPU totals per function come from the span payload: the OffCPU view
	// itself is per lane, so this is the only faithful function breakdown.
	if len(d.Spans) > 0 {
		type offFn struct {
			name  string
			off   float64
			spans int
		}
		agg := map[string]*offFn{}
		for _, p := range d.Spans {
			if p.OffCPUMS <= 0 {
				continue
			}
			name := p.Function
			if name == "" {
				name = "(unknown)"
			}
			entry := agg[name]
			if entry == nil {
				entry = &offFn{name: name}
				agg[name] = entry
			}
			entry.off += p.OffCPUMS
			entry.spans++
		}
		rows := make([]*offFn, 0, len(agg))
		for _, entry := range agg {
			rows = append(rows, entry)
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].off == rows[j].off {
				return rows[i].name < rows[j].name
			}
			return rows[i].off > rows[j].off
		})
		if len(rows) > mdkOffCPUTopLimit {
			rows = rows[:mdkOffCPUTopLimit]
		}
		if len(rows) > 0 {
			b.WriteString("| 函数 | off-CPU（ms） | span 数 |\n")
			b.WriteString("|---|---:|---:|\n")
			for _, row := range rows {
				fmt.Fprintf(b, "| %s | %s | %s |\n",
					mdkCell(row.name), mdkNumber(row.off), mdkInt(row.spans))
			}
			b.WriteString("\n")
		}
	}
}

// --- 内核栈 -------------------------------------------------------------------

func writeMDStacks(b *strings.Builder, d Data) {
	if d.Flamegraph == nil {
		return
	}
	fg := d.Flamegraph
	b.WriteString("## 内核栈\n\n")
	if !fg.Status.Available {
		reason := strings.TrimSpace(fg.Status.Reason)
		if reason == "" {
			reason = "未提供原因"
		}
		fmt.Fprintf(b, "- 不可用：%s\n\n", mdkOneLine(reason))
		return
	}
	fmt.Fprintf(b, "- 状态：`available` ｜ 采样点：%s ｜ 唯一栈：%s\n\n",
		mdkUint(fg.Meta.Samples), mdkInt(fg.Meta.UniqueStacks))

	if len(fg.TopNPU) > 0 {
		rows := fg.TopNPU
		if len(rows) > mdkStackTopLimit {
			rows = rows[:mdkStackTopLimit]
		}
		b.WriteString("| 栈帧 | 模块 | 采样 | self | self 占比 | 热力 | 类别 |\n")
		b.WriteString("|---|---|---:|---:|---:|---|---|\n")
		for _, row := range rows {
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s%% | %s | %s |\n",
				mdkCell(row.Name),
				mdkCell(row.Module),
				mdkUint(row.Samples),
				mdkUint(row.Self),
				mdkNumber(row.SelfPct),
				"`"+Bar(row.SelfPct/100.0, 12)+"`",
				mdkCell(row.Category),
			)
		}
		b.WriteString("\n")
	}

	if len(fg.Categories) > 0 {
		b.WriteString("| 类别 | 采样 | 占比 | 分布 |\n")
		b.WriteString("|---|---:|---:|---|\n")
		for _, row := range fg.Categories {
			fmt.Fprintf(b, "| %s | %s | %s%% | %s |\n",
				mdkCell(row.Name), mdkUint(row.Samples), mdkNumber(row.Pct),
				"`"+Bar(row.Pct/100.0, 16)+"`")
		}
		b.WriteString("\n")
	}
}

// --- 提交路径 -------------------------------------------------------------------

// writeMDSubmit renders the three panels that describe the submission path: the
// exact call counts measured inside the probe, where the copied bytes go, and how
// many doorbells the driver raises per submission. They are one chain and belong
// in one chapter.
func writeMDSubmit(b *strings.Builder, d Data) {
	if len(d.ProbeStats) == 0 && len(d.MemcpyDirections) == 0 && len(d.DriverDoorbells) == 0 {
		return
	}
	b.WriteString("## 提交路径\n\n")

	if len(d.ProbeStats) > 0 {
		b.WriteString("### 实测调用计数\n\n")
		b.WriteString("BPF 探针内直接计数，不受采样与丢包影响；这里的次数是事实，不是估计。\n\n")
		rows := append([]ProbeStatRow(nil), d.ProbeStats...)
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Entries == rows[j].Entries {
				return rows[i].Function < rows[j].Function
			}
			return rows[i].Entries > rows[j].Entries
		})
		if len(rows) > 15 {
			rows = rows[:15]
		}
		maxEntries := barScale(func() []float64 {
			out := make([]float64, len(rows))
			for i, r := range rows {
				out[i] = float64(r.Entries)
			}
			return out
		}())
		b.WriteString("| 函数 | 类别 | 调用次数 | 速率/s | 已过滤 | 占比 |\n")
		b.WriteString("|---|---|---:|---:|---:|---|\n")
		for _, r := range rows {
			share := 0.0
			if maxEntries > 0 {
				share = float64(r.Entries) / maxEntries
			}
			rate := mdkNA
			if r.Rate > 0 {
				rate = mdkNumber(r.Rate)
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n",
				mdkCell(r.Function), mdkCell(r.Category), mdkUint(r.Entries), rate,
				mdkUint(r.Filtered), "`"+Bar(share, 14)+"`")
		}
		b.WriteString("\n")
	}

	if len(d.MemcpyDirections) > 0 {
		b.WriteString("### memcpy 方向分布\n\n")
		b.WriteString("按 `memcpy_kind` 汇总：0=H2H、1=H2D、2=D2H、3=D2D。缺 `size_bytes` 的调用只计次数与耗时，\n")
		b.WriteString("不把未知大小当成 0 字节。\n\n")
		b.WriteString("| 方向 | 次数 | 字节 | 耗时（ms） | 字节分布 |\n")
		b.WriteString("|---|---:|---:|---:|---|\n")
		maxBytes := 0.0
		for _, r := range d.MemcpyDirections {
			if v := float64(r.Bytes); v > maxBytes {
				maxBytes = v
			}
		}
		for _, r := range d.MemcpyDirections {
			share := 0.0
			if maxBytes > 0 {
				share = float64(r.Bytes) / maxBytes
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n",
				mdkCell(r.Direction), mdkInt(r.Count), mdkInt64(r.Bytes),
				mdkNumber(r.DurationMS), "`"+Bar(share, 14)+"`")
		}
		b.WriteString("\n")
	} else {
		b.WriteString("### memcpy 方向分布\n\n")
		b.WriteString("本节为空：span 里没有 `memcpy_kind` / `size_bytes`。当前采集不产出这两个字段，\n")
		b.WriteString("因此无法判断搬运方向；不要把「没有方向数据」读成「没有 memcpy」。\n\n")
	}

	if len(d.DriverDoorbells) > 0 {
		b.WriteString("### 驱动门铃与提交比值\n\n")
		if d.DriverDoorbellRatio > 0 {
			fmt.Fprintf(b, "门铃 / 提交 速率比：**%s**（doorbell ÷ submit）。\n\n", mdkNumber(d.DriverDoorbellRatio))
		} else {
			b.WriteString("比值不可用（doorbell 或 submit 速率为 0）。\n\n")
		}
		b.WriteString("| 指标 | handler | 计数 | 速率/s |\n")
		b.WriteString("|---|---|---:|---:|\n")
		for _, r := range d.DriverDoorbells {
			fmt.Fprintf(b, "| %s | %s | %s | %s |\n",
				mdkCell(r.Metric), mdkCell(r.Handler), mdkInt64(r.Count), mdkNumber(r.Rate))
		}
		b.WriteString("\n读法：比值 ≈ 1 表示一次提交一次门铃；< 1 表示一次门铃覆盖多次提交（批处理）；\n")
		b.WriteString("> 1 表示一次提交触发多次门铃。\n\n")
	}
}

// --- 设备与链路 ---------------------------------------------------------------

var mdkDeviceBucketTitles = [4]string{
	"利用率与频率",
	"HBM、温度与功耗",
	"ECC、PCIe 与健康",
	"其他",
}

// mdkDeviceBucket maps one metric name to a semantic group. ECC/health is
// checked before HBM so a name like npu_hbm_ecc lands in the health group, and
// util is checked before HBM so npu_hbm_utilization stays a utilization metric.
func mdkDeviceBucket(name string) int {
	lower := strings.ToLower(name)
	switch {
	case mdkContainsAny(lower, "ecc", "pcie", "health", "error", "link", "hccs", "sfp"):
		return 2
	case mdkContainsAny(lower, "util", "usage", "freq", "clock", "aicore", "ai_core",
		"aivector", "ai_vector", "aicpu", "ctrlcpu", "vectorcore", "bandwidth", "bw"):
		return 0
	case mdkContainsAny(lower, "hbm", "temp", "power", "voltage", "volt", "memory", "mem"):
		return 1
	default:
		return 3
	}
}

func writeMDDevice(b *strings.Builder, d Data) {
	series := mdkSeriesByID(d.Metrics)
	stats := mdkFilterStats(d.Metrics, func(source string) bool {
		s := strings.ToLower(source)
		return strings.Contains(s, "dcmi") || strings.Contains(s, "npu-smi")
	})
	if len(stats) == 0 {
		return
	}
	b.WriteString("## 设备与链路\n\n")
	var buckets [4][]MetricStat
	for _, stat := range stats {
		idx := mdkDeviceBucket(stat.Name)
		buckets[idx] = append(buckets[idx], stat)
	}
	for i, rows := range buckets {
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(b, "### %s\n\n", mdkDeviceBucketTitles[i])
		mdkWriteMetricTable(b, mdkSortStats(rows), series)
	}
}

// --- 驱动层 -------------------------------------------------------------------

func writeMDDriver(b *strings.Builder, d Data) {
	series := mdkSeriesByID(d.Metrics)
	stats := mdkFilterStats(d.Metrics, func(source string) bool {
		return strings.Contains(strings.ToLower(source), "driver")
	})
	if len(stats) == 0 {
		return
	}
	b.WriteString("## 驱动层\n\n")
	mdkWriteMetricTable(b, mdkSortStats(stats), series)
}

// --- 内存与网络 ---------------------------------------------------------------

func writeMDMemNet(b *strings.Builder, d Data) {
	series := mdkSeriesByID(d.Metrics)
	stats := mdkFilterStats(d.Metrics, func(source string) bool {
		s := strings.ToLower(source)
		return strings.Contains(s, "memnet") || strings.HasPrefix(s, "net")
	})
	if len(stats) == 0 {
		return
	}
	b.WriteString("## 内存与网络\n\n")
	mdkWriteMetricTable(b, mdkSortStats(stats), series)
}

// --- 进程与主机 ---------------------------------------------------------------

func writeMDRuntime(b *strings.Builder, d Data) {
	series := mdkSeriesByID(d.Metrics)
	stats := mdkFilterStats(d.Metrics, func(source string) bool {
		s := strings.ToLower(source)
		return strings.Contains(s, "proc") || strings.Contains(s, "system") || strings.Contains(s, "prometheus")
	})
	if len(stats) == 0 {
		return
	}
	b.WriteString("## 进程与主机\n\n")
	sorted := mdkSortStats(stats)
	truncated := false
	if len(sorted) > mdkRuntimeLimit {
		sorted = sorted[:mdkRuntimeLimit]
		truncated = true
	}
	mdkWriteMetricTable(b, sorted, series)
	if truncated {
		fmt.Fprintf(b, "（仅显示前 %d 项指标）\n\n", mdkRuntimeLimit)
	}
}

// --- 算子级 -------------------------------------------------------------------

func writeMDOps(b *strings.Builder, d Data) {
	if d.OpsTrace == nil {
		return
	}
	trace := d.OpsTrace
	b.WriteString("## 算子级\n\n")
	summary := "- 来源：" + mdkVal(trace.Source) + " ｜ 事件数：" +
		mdkInt64(trace.TotalEvents)
	if trace.WindowS > 0 {
		summary += " ｜ 时间窗：" + mdkNumber(trace.WindowS) + " s"
	}
	if trace.Tokens > 0 {
		summary += " ｜ tokens：" + mdkInt64(trace.Tokens)
	}
	b.WriteString(summary + "\n\n")

	if len(trace.ByName) == 0 {
		b.WriteString("没有按算子聚合的明细，只能给出上面的计数。\n\n")
		return
	}
	rows := append([]ops.NameRow(nil), trace.ByName...)
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].SumDurMS == rows[j].SumDurMS {
			return rows[i].Name < rows[j].Name
		}
		return rows[i].SumDurMS > rows[j].SumDurMS
	})
	truncated := false
	if len(rows) > mdkOpsTopLimit {
		rows = rows[:mdkOpsTopLimit]
		truncated = true
	}
	b.WriteString("| 算子 | 次数 | 总耗时（ms） | 每秒 | 占比 | 分布 |\n")
	b.WriteString("|---|---:|---:|---:|---:|---|\n")
	for _, row := range rows {
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s%% | %s |\n",
			mdkCell(row.Name),
			mdkInt64(row.Count),
			mdkNumber(row.SumDurMS),
			mdkNumber(row.PerSecond),
			mdkNumber(row.SharePct),
			"`"+Bar(row.SharePct/100.0, 16)+"`",
		)
	}
	b.WriteString("\n")
	if truncated {
		fmt.Fprintf(b, "（仅显示前 %d 个算子）\n\n", mdkOpsTopLimit)
	}
}

// --- 不可用项 -----------------------------------------------------------------

func writeMDUnavailable(b *strings.Builder, d Data) {
	type item struct {
		name   string
		reason string
	}
	var items []item
	add := func(name, reason string) {
		reason = strings.TrimSpace(reason)
		if reason == "" {
			return
		}
		items = append(items, item{name: name, reason: reason})
	}

	if mdkSectionVisible(d.Groups, "flame") && d.Flamegraph != nil {
		add("内核栈", d.Flamegraph.Status.Reason)
	}
	if mdkMetricSectionVisible(d.Groups) && d.Metrics != nil {
		add("指标", d.Metrics.Reason)
	}
	if mdkSectionVisible(d.Groups, "host") {
		add("负载-延迟视图", d.ViewsV2.LoadLatency.Status.Reason)
		add("off-CPU 视图", d.ViewsV2.OffCPU.Status.Reason)
		add("算子树图", d.ViewsV2.OperatorTreemap.Status.Reason)
		add("服务拓扑", d.ViewsV2.ServiceTopology.Status.Reason)
		add("延迟热图", d.Views.LatencyHeatmap.Reason)
		add("亚秒热图", d.Views.SubsecondHeatmap.Reason)
		add("函数分位带", d.Views.AggregateBands.Reason)
		add("尾队列对比", d.Views.TailCohort.Reason)
	}

	b.WriteString("## 不可用项\n\n")
	if len(items) == 0 {
		b.WriteString("无。\n\n")
		return
	}
	b.WriteString("| 项 | 原因 |\n")
	b.WriteString("|---|---|\n")
	for _, it := range items {
		fmt.Fprintf(b, "| %s | %s |\n", mdkCell(it.name), mdkCell(it.reason))
	}
	b.WriteString("\n")
}

// --- 怎么看 -------------------------------------------------------------------

func writeMDHowToRead(b *strings.Builder, d Data) {
	b.WriteString("## 怎么看\n\n")
	b.WriteString("- 采样不等于计数：span 只是被采到的调用，表里的「次数」是样本数，不能当作真实调用量；真实计数见 probe 统计或 HTML 版。\n")
	b.WriteString("- host 耗时不是算子耗时：这里的时间是 host 侧 ACL/HCCL 调用的 wall time，包含排队与同步等待，不等于 device kernel 执行时间。\n")
	b.WriteString("- 缺数据不补 0：缺失或不适用一律写 `—` 或整节省略；表里的 0 只表示确实测到了 0。\n")
	b.WriteString("- 判定是阈值+证据：「判定与证据」每条结论都由阈值和数值触发，改阈值会改结论，置信度不是概率。\n")
	b.WriteString("- 时钟域不同：指标是周期采样，不能和单条 span 逐调用对齐；设备 busy 是区间并集，kernel/memcpy/HCCL 可能重叠。\n")
	if len(d.Groups) > 0 {
		fmt.Fprintf(b, "- 本文件按所选类别导出（`%s`）：未选类别整节不出现，因此单类文件本身就是完整文档。\n",
			mdkOneLine(strings.Join(d.Groups, ",")))
	}
	b.WriteString("\n")
	b.WriteString("- 表里的 `趋势` 与 `分布` 是终端字符图：`▁` 最低、`█` 最高，`█`/`░` 是占比条；等宽字体下直接看形状，不需要图片。\n")

}

// --- metrics table helper -----------------------------------------------------

func mdkFilterStats(metrics *MetricsData, keep func(source string) bool) []MetricStat {
	if metrics == nil {
		return nil
	}
	out := make([]MetricStat, 0, len(metrics.Stats))
	for _, stat := range metrics.Stats {
		if keep(stat.Source) {
			out = append(out, stat)
		}
	}
	return out
}

// mdkSortStats orders stats by name, then device, then id, so the same input
// always produces the same table order regardless of map iteration.
func mdkSortStats(stats []MetricStat) []MetricStat {
	out := append([]MetricStat(nil), stats...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		if out[i].Device != out[j].Device {
			return out[i].Device < out[j].Device
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// mdkSeriesByID indexes the columnar series so a stat row can show its trend.
// The series and the stats share the same ID.
func mdkSeriesByID(metrics *MetricsData) map[string]MetricSeries {
	out := make(map[string]MetricSeries)
	if metrics == nil {
		return out
	}
	for _, s := range metrics.Series {
		out[s.ID] = s
	}
	return out
}

// mdkWriteMetricTable renders the statistics table plus a terminal sparkline of
// each series, so the shape is visible in a plain terminal or a Markdown viewer.
func mdkWriteMetricTable(b *strings.Builder, stats []MetricStat, series map[string]MetricSeries) {
	b.WriteString("| 指标 | 单位 | 最小 | 均值 | p95 | 最大 | 点数 | 趋势 |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|---:|---|\n")
	for _, stat := range stats {
		name := stat.Name
		if strings.TrimSpace(stat.Device) != "" {
			name += "（" + stat.Device + "）"
		}
		unit := strings.TrimSpace(stat.Unit)
		if unit == "" {
			unit = mdkNA
		}
		trend := mdkNA
		if s, ok := series[stat.ID]; ok {
			trend = "`" + SparklineOfSeries(s) + "`"
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s | %s |\n",
			mdkCell(name),
			mdkCell(unit),
			mdkNumber(stat.Min),
			mdkNumber(stat.Mean),
			mdkNumber(stat.P95),
			mdkNumber(stat.Max),
			mdkInt(stat.Points),
			trend,
		)
	}
	b.WriteString("\n")
}

// --- small helpers ------------------------------------------------------------

// mdkNearestCDF returns the delay of the CDF point closest to the requested
// percentile. Ties resolve to the lower percentile because the points are
// sorted first, which keeps the output deterministic.
func mdkNearestCDF(points []CDFPoint, target float64) (float64, bool) {
	if len(points) == 0 {
		return 0, false
	}
	sorted := append([]CDFPoint(nil), points...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].P < sorted[j].P })
	best := sorted[0]
	bestDiff := math.Abs(best.P - target)
	for _, point := range sorted[1:] {
		if diff := math.Abs(point.P - target); diff < bestDiff {
			best, bestDiff = point, diff
		}
	}
	return best.D, true
}

func mdkCDFMax(points []CDFPoint) float64 {
	max := 0.0
	for i, point := range points {
		if i == 0 || point.D > max {
			max = point.D
		}
	}
	return max
}

func mdkContainsAny(s string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// mdkCell keeps a value inside one Markdown table cell: pipes are escaped and
// newlines flattened so a row can never break the table.
func mdkCell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if strings.TrimSpace(s) == "" {
		return mdkNA
	}
	return s
}

// mdkVal renders a scalar inside a bullet, back-quoted when present.
func mdkVal(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return mdkNA
	}
	return "`" + strings.ReplaceAll(s, "`", "'") + "`"
}

// mdkInt renders a count. Counts are exact observations, so they never get a
// decimal point.
func mdkInt(v int) string {
	return strconv.Itoa(v)
}

func mdkInt64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func mdkUint(v uint64) string {
	return strconv.FormatUint(v, 10)
}

// mdkMS renders a millisecond value with its unit.
func mdkMS(v float64) string {
	return "`" + mdkNumber(v) + " ms`"
}

// mdkNumber formats a float deterministically without scientific notation and
// without trailing noise. Zero stays "0" so a measured zero is distinguishable
// from a missing value (which mdkCell renders as "—").
func mdkNumber(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return mdkNA
	}
	abs := math.Abs(v)
	switch {
	case abs == 0:
		return "0"
	case abs >= 10000:
		return strconv.FormatFloat(v, 'f', 0, 64)
	case abs >= 100:
		return strconv.FormatFloat(v, 'f', 1, 64)
	case abs >= 1:
		return strconv.FormatFloat(v, 'f', 2, 64)
	case abs >= 0.01:
		return strconv.FormatFloat(v, 'f', 3, 64)
	default:
		return strconv.FormatFloat(v, 'f', 6, 64)
	}
}

// mdkOneLine flattens a free-form string for a bullet or an alt-text line.
func mdkOneLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

// mdkAlt escapes the characters that would break Markdown image alt text.
func mdkAlt(s string) string {
	s = mdkOneLine(s)
	s = strings.ReplaceAll(s, "]", `\]`)
	s = strings.ReplaceAll(s, "[", `\[`)
	return s
}

func mdkJoinInts(values []int) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, strconv.Itoa(value))
	}
	return strings.Join(parts, ", ")
}
