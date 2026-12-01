package report

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// MemNetChart is one rendered memory/IOMMU/network chart.
//
// These charts are built from the live metric series rather than the static
// chart catalog in template.html. The catalog is keyed by precomputed
// data/*.json files produced for the span pipeline; the memnet/net sources
// instead arrive as cann.metrics.v1 series inside DATA.metrics. Without this
// projection the whole memory/IOMMU finding would be collected, written to
// metrics.jsonl, and then never drawn.
type MemNetChart struct {
	// ID is the chart number from INCREMENTAL-METRICS-REPORT.md (1..16), used
	// only for ordering and for correlating the report with the plan.
	Seq      int    `json:"seq"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Question string `json:"question,omitempty"`
	Kind     string `json:"kind"` // line|counter|histogram|ratio
	Unit     string `json:"unit"`
	Source   string `json:"source"`
	// Threshold paints a target line (e.g. 0.90 for a hit-rate goal). Zero
	// means no line, which is why a legitimate 0 threshold must be encoded
	// with ThresholdSet instead.
	Threshold    float64 `json:"threshold,omitempty"`
	ThresholdSet bool    `json:"threshold_set,omitempty"`
	// ThresholdLabel explains the line, because a bare number is not readable.
	ThresholdLabel string         `json:"threshold_label,omitempty"`
	Series         []MemNetSeries `json:"series"`
	// Note carries the reading instruction, so a flat line is not misread.
	Note string `json:"note,omitempty"`
}

// MemNetSeries is one line or one stacked bar in a MemNetChart.
type MemNetSeries struct {
	Label string `json:"label"`
	// Stack groups bars that share a bar (histogram charts).
	Stack string    `json:"stack,omitempty"`
	Unit  string    `json:"unit"`
	Kind  string    `json:"kind"` // line|bar
	T     []float64 `json:"t"`
	V     []float64 `json:"v"`
	Last  float64   `json:"last"`
	Mean  float64   `json:"mean"`
	Max   float64   `json:"max"`
	// Histogram fields, set only when the underlying series is a histogram.
	Bounds []float64 `json:"bounds,omitempty"`
	Counts []float64 `json:"counts,omitempty"`
}

// memnetChartPlans maps each plan chart number to the metric series that feed
// it. Order is the plan's priority order (P0 first), which is also the reading
// order: the amplification evidence leads, water level follows.
//
// A chart is emitted only when at least one of its metrics produced a series,
// so a run without --memory yields zero charts instead of empty frames.
var memnetChartPlans = []memnetChartPlan{
	{
		Seq: 1, Title: "memcpy 尺寸分布", Kind: "histogram", Unit: "bytes",
		Subtitle: "直方图 · x=尺寸 · y=调用数 · 按方向堆叠",
		Question: "时间是被大块搬运占掉的，还是被几十万次小拷贝切碎的？",
		Metrics:  []string{"npu_memcpy_size_bytes"},
		Note:     "峰值若集中在 <1KB 左端，说明主路径是小包，会经 IOMMU 放大成 4KB 地址分配。",
	},
	{
		Seq: 2, Title: "IOVA 分配尺寸分布", Kind: "histogram", Unit: "bytes",
		Subtitle: "直方图 · x=分配尺寸 · y=分配次数",
		Question: "上层搬 300 字节，下层却分配了多大一块地址空间？",
		Metrics:  []string{"npu_iova_alloc_size_bytes"},
		Note:     "与图 1 对照：上层峰值在 256B–1KB、下层在 4KB，即小包被放大 4–16 倍。",
	},
	{
		Seq: 3, Title: "IOVA 慢路径占比", Kind: "counter", Unit: "count",
		Subtitle: "速率 · alloc_iova(rbtree) vs alloc_iova_fast(缓存)",
		Question: "快路径本该命中缓存，有多少落到了 rbtree？",
		Metrics:  []string{"npu_iova_slowpath_total", "npu_iova_fastpath_total"},
		Note:     "慢路径占比越高，CPU 时间越多地消耗在锁与红黑树操作上。",
	},
	{
		Seq: 4, Title: "IOVA 缓存命中率", Kind: "ratio", Unit: "ratio",
		Subtitle:       "1 - miss/get · 叠加 90% 目标线",
		Question:       "根因图：IOVA 缓存到底命中了没有？",
		Metrics:        []string{"npu_iova_rcache_hit_ratio"},
		Threshold:      0.90,
		ThresholdSet:   true,
		ThresholdLabel: "90% 目标命中率",
		Note:           "贴着 0% 说明每个 IOVA 都现算；配合 free=0 说明 magazine 永不回填。",
	},
	{
		Seq: 5, Title: "IOVA 分配速率 vs memcpy 速率", Kind: "counter", Unit: "count",
		Subtitle: "速率 · 每次拷贝触发几次 IOVA 分配",
		Question: "放大系数有多大？两条线是否同步波动？",
		Metrics:  []string{"npu_iova_alloc_ops_total", "npu_memcpy_ops_total"},
		Note:     "比值即下方 dma_map_per_memcpy；两线同涨同落说明分配是被拷贝直接驱动的。",
	},
	{
		Seq: 6, Title: "IOVA 分配延迟分布", Kind: "histogram", Unit: "nanoseconds",
		Subtitle: "直方图 · x=耗时 · y=次数",
		Question: "是「多但快」，还是「多且慢」？",
		Metrics:  []string{"npu_iova_alloc_latency_ns"},
		Note:     "用于判断优化成本：多但快则不值得优化；多且慢才是 P0。",
	},
	{
		Seq: 7, Title: "dma_map / memcpy 比值", Kind: "ratio", Unit: "ratio",
		Subtitle: "每次 memcpy 对应几次地址映射",
		Question: "有没有重复映射？",
		Metrics:  []string{"npu_dma_map_per_memcpy"},
		Note:     ">1 表示一次拷贝映射了不止一页，存在重复映射。",
	},
	{
		Seq: 8, Title: "halMemAlloc 分配方式", Kind: "counter", Unit: "count",
		Subtitle: "按 policy × bandwidth × p2p 拆分",
		Question: "底层用的是哪种分配方式？这是你要的答案。",
		Metrics:  []string{"npu_hal_alloc_ops_total"},
		Note:     "全 DDR 说明模型不占 HBM；结合图 12 的每卡水位印证。",
	},
	{
		Seq: 9, Title: "aclrtMalloc 分配速率", Kind: "counter", Unit: "count",
		Subtitle: "速率 · 分配口径",
		Question: "分配是否是瓶颈？",
		Metrics:  []string{"npu_acl_alloc_ops_total", "npu_hal_alloc_ops_total"},
		Note:     "稳态只有个位数/秒，可据此排除「分配慢」这一假设，避免浪费时间优化 malloc。",
	},
	{
		Seq: 10, Title: "memcpy 方向占比", Kind: "counter", Unit: "count",
		Subtitle: "速率 · H2H / H2D / D2H / D2D",
		Question: "主路径是主机到设备，还是设备内部？",
		Metrics:  []string{"npu_memcpy_ops_total"},
		Note:     "H2D 主导说明主机→设备是主路径，小包化会同时放大 PCIe 与 IOMMU 开销。",
	},
	{
		Seq: 11, Title: "HBM 每卡水位", Kind: "line", Unit: "ratio",
		Subtitle:       "每卡占用率 · 叠加 90% 告警线",
		Question:       "容量还剩多少？",
		Metrics:        []string{"npu_hbm_used_ratio"},
		Threshold:      0.90,
		ThresholdSet:   true,
		ThresholdLabel: "90% 告警线",
		Note:           "接近告警线时最先出问题的是碎片化导致的分配失败，而不是总量不足。",
	},
	{
		Seq: 12, Title: "HBM 带宽利用率", Kind: "line", Unit: "ratio",
		Subtitle: "每卡带宽利用率",
		Question: "HBM 带宽是不是瓶颈？",
		Metrics:  []string{"npu_hbm_bandwidth_util_ratio"},
		Note:     "长期低位说明带宽富余，瓶颈不在 HBM。",
	},
	{
		Seq: 13, Title: "HBM 温度", Kind: "line", Unit: "celsius",
		Subtitle: "每卡 HBM 温度",
		Question: "过热是否导致降频？",
		Metrics:  []string{"npu_hbm_temperature_celsius"},
		Note:     "温度升高会先降频，表现为 AICore 波动，需与算力曲线一起看。",
	},
	{
		Seq: 14, Title: "TCP 重传与丢包", Kind: "counter", Unit: "count",
		Subtitle: "速率 · 重传 / 丢包",
		Question: "网络是否拖慢了推理？",
		Metrics:  []string{"npu_tcp_retrans_total", "npu_tcp_loss_total"},
		Note:     "只统计目标进程自身同步发起的重传；定时器触发的重传在软中断里跑，归因不到进程，所以这是下界。",
	},
	{
		Seq: 15, Title: "探针健康度", Kind: "ratio", Unit: "count",
		Subtitle: "entries / dropped / missing_inflight · available",
		Question: "这些 0 是「真的没发生」，还是「根本没采到」？",
		Metrics: []string{
			"npu_mem_probe_entries_total",
			"npu_mem_probe_dropped_total",
			"npu_mem_probe_missing_inflight_total",
			"npu_mem_observability_ok",
		},
		Note: "entries=0 的探针在页面上标灰，对应 available=false，不会被读成「压力为 0」。",
	},
	{
		Seq: 16, Title: "TCP 发送尺寸分布", Kind: "histogram", Unit: "bytes",
		Subtitle: "直方图 · x=单次发送字节 · y=次数",
		Question: "网络侧是不是也在搬小包？",
		Metrics:  []string{"npu_tcp_send_size_bytes"},
		Note:     "小包占比高时，重传与协议开销的占比会被显著放大。",
	},
}

// memnetChartPlan is one row of memnetChartPlans.
type memnetChartPlan struct {
	Seq            int
	Title          string
	Subtitle       string
	Question       string
	Kind           string
	Unit           string
	Metrics        []string
	Threshold      float64
	ThresholdSet   bool
	ThresholdLabel string
	Note           string
}

// buildMemNetCharts projects the memnet/net metric series into ordered charts.
//
// One chart may consume several series (the slow/fast split, the per-device
// HBM lines). Series are matched by metric name and then split by their
// distinguishing labels, so "NPU-0" and "NPU-1" become two lines in one chart
// instead of two charts. An unlabeled series is the whole-machine aggregate and
// keeps its own single line: for a ratio metric that is the only line there is,
// so dropping it would silently remove the root-cause chart.
func buildMemNetCharts(m *MetricsData) []MemNetChart {
	if m == nil || !m.Available || len(m.Series) == 0 {
		return nil
	}
	byMetric := map[string][]MetricSeries{}
	var sources []string
	seenSource := map[string]bool{}
	for _, series := range m.Series {
		byMetric[metricBaseName(series.Name)] = append(byMetric[metricBaseName(series.Name)], series)
		if series.Source != "" && !seenSource[series.Source] {
			seenSource[series.Source] = true
			sources = append(sources, series.Source)
		}
	}
	// Only charts backed by an attached memnet/net source are built: plotting a
	// probe that never ran would draw an empty axis and imply "zero".
	charts := make([]MemNetChart, 0, len(memnetChartPlans))
	for _, plan := range memnetChartPlans {
		chart := MemNetChart{
			Seq: plan.Seq, Title: plan.Title, Subtitle: plan.Subtitle,
			Question: plan.Question, Kind: plan.Kind, Unit: plan.Unit,
			Threshold: plan.Threshold, ThresholdSet: plan.ThresholdSet,
			ThresholdLabel: plan.ThresholdLabel, Note: plan.Note,
		}
		// origin[i] records which metric plan.Series[i] came from, so colliding
		// labels can be qualified without adding state to the public struct.
		var origin []string
		for _, metric := range plan.Metrics {
			for _, series := range byMetric[metric] {
				ms, ok := memNetSeriesFromMetric(series, plan.Kind)
				if !ok {
					continue
				}
				if chart.Source == "" {
					chart.Source = series.Source
				}
				chart.Series = append(chart.Series, ms)
				origin = append(origin, metric)
			}
		}
		if len(chart.Series) == 0 {
			continue
		}
		// A chart that plots several metrics can end up with every line labelled
		// the same way: figure 14 plots tcp retransmit and tcp loss, both on
		// device "host", so both lines came out as "host" and neither the legend
		// nor the tooltip said which was which. When the plan draws more than one
		// metric and labels collide, qualify each label with a short metric tag.
		if len(plan.Metrics) > 1 {
			memnetDisambiguateMetricLabels(chart.Series, origin)
		}
		if chart.Kind == "histogram" {
			chart.Series = memnetStackHistogram(chart.Series)
		} else {
			chart.Series = memnetOrderSeries(chart.Series, plan.Kind)
		}
		charts = append(charts, chart)
	}
	_ = sources
	return charts
}

// memnetDisambiguateMetricLabels qualifies colliding series labels with a short
// tag derived from the metric they came from.
//
// It only acts when the same label appears more than once, so a chart whose
// lines are already distinguishable (e.g. the slow/fast split, which differs by
// route) is left alone. The tag is the metric name with the npu_ prefix and the
// trailing _total/_ratio suffix trimmed: "npu_tcp_retrans_total" -> "tcp_retrans".
func memnetDisambiguateMetricLabels(series []MemNetSeries, origin []string) {
	counts := map[string]int{}
	for i := range series {
		counts[series[i].Label]++
	}
	for i := range series {
		if counts[series[i].Label] < 2 {
			continue
		}
		if i >= len(origin) || origin[i] == "" {
			continue
		}
		tag := memnetMetricTag(origin[i])
		if tag == "" {
			continue
		}
		if series[i].Label == "" {
			series[i].Label = tag
		} else {
			series[i].Label = series[i].Label + " " + tag
		}
		if series[i].Stack != "" {
			series[i].Stack = series[i].Label
		}
	}
}

// memnetMetricTag shortens a metric name into a legend tag.
func memnetMetricTag(metric string) string {
	tag := strings.TrimPrefix(metric, "npu_")
	for _, suffix := range []string{"_total", "_ratio"} {
		tag = strings.TrimSuffix(tag, suffix)
	}
	return tag
}

// memNetBookkeepingLabels are projected onto every point and carry no// information about which physical thing a line describes. They must not split
// a series.
var memNetBookkeepingLabels = map[string]struct{}{
	"source": {}, "confidence": {}, "cgroup": {}, "tid": {},
	"arch": {}, "probe": {}, "status": {}, "reason": {},
	"available": {}, "metric": {}, "device": {},
}

// metricBaseName strips the percentile suffix the projection appends to
// histogram series. A histogram is projected as one series per percentile
// ("npu_memcpy_size_bytes:p50"), so matching on the raw name would never find
// the distribution chart's metric.
func metricBaseName(name string) string {
	if idx := strings.LastIndex(name, ":p"); idx > 0 {
		if _, err := strconv.ParseFloat(name[idx+2:], 64); err == nil {
			return name[:idx]
		}
	}
	return name
}

// metricPercentileSuffix returns ":p50"/":p95"/":p99" for a projected histogram
// series, or "" for any other series.
func metricPercentileSuffix(name string) string {
	if idx := strings.LastIndex(name, ":p"); idx > 0 {
		if _, err := strconv.ParseFloat(name[idx+2:], 64); err == nil {
			return name[idx:]
		}
	}
	return ""
}

// memNetSeriesFromMetric converts one projected series into a chart series.
func memNetSeriesFromMetric(series MetricSeries, chartKind string) (MemNetSeries, bool) {
	label := memNetSeriesLabel(series)
	out := MemNetSeries{
		Label: label,
		Unit:  series.Unit,
		T:     series.T,
		V:     series.V,
	}
	switch chartKind {
	case "histogram":
		// A histogram series in the projection carries one percentile per
		// series; the raw bucket layout is not preserved, so the chart uses the
		// scalar value (a size or latency in the metric's own unit) as the
		// measurement instead of inventing a bucket ladder. The percentile is
		// part of the label so p50/p95/p99 stay distinguishable, and so two
		// directions keep their own bars.
		out.Kind = "bar"
		if percentile := metricPercentileSuffix(series.Name); percentile != "" {
			if label == "" {
				label = percentile
			} else {
				label = label + " " + percentile
			}
			out.Label = label
		}
		out.Stack = label
	case "counter":
		out.Kind = "line"
		out.Unit = "count"
	default:
		out.Kind = "line"
	}
	stats := memNetSeriesStats(series.V)
	out.Last, out.Mean, out.Max = stats[0], stats[1], stats[2]
	return out, len(series.V) > 0
}

// memNetSeriesLabel renders the distinguishing labels of a series, e.g.
// "kind=h2d" or "NPU-3" or "route=fast". Empty means a single aggregate line.
//
// The device identity lives in MetricSeries.Device, so it is the fallback for a
// series whose only extra labels are the projection's bookkeeping dimensions.
// A "device" label is honored as well, because some sources record the card in
// the label set instead of the Device field; without that, every card's line
// would come out as the same empty label and collapse into one indistinguishable
// series.
//
// "probe" is included because the probe-health metrics (entries, dropped,
// missing_inflight, observability_ok) are emitted once per probe with the probe
// name in that label and nothing else distinguishing. Dropping it drew 46
// anonymous lines in one chart, which is unreadable and impossible to attribute.
func memNetSeriesLabel(series MetricSeries) string {
	var parts []string
	for _, key := range []string{"kind", "route", "policy", "bw", "p2p", "page_type", "comm", "probe"} {
		if value := strings.TrimSpace(series.Labels[key]); value != "" {
			parts = append(parts, key+"="+value)
		}
	}
	if len(parts) == 0 {
		if device := strings.TrimSpace(series.Labels["device"]); device != "" {
			return device
		}
		if device := strings.TrimSpace(series.Device); device != "" {
			return device
		}
	}
	return strings.Join(parts, " ")
}

// memNetSeriesStats returns last, mean and max of a value column.
func memNetSeriesStats(values []float64) [3]float64 {
	var last, sum, maxValue float64
	valid := 0
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		last = v
		sum += v
		if valid == 0 || v > maxValue {
			maxValue = v
		}
		valid++
	}
	if valid == 0 {
		return [3]float64{}
	}
	return [3]float64{last, sum / float64(valid), maxValue}
}

// memnetOrderSeries puts bars in a stable order so the legend does not shuffle
// between runs, and keeps per-device lines sorted (NPU-0 before NPU-10).
func memnetOrderSeries(series []MemNetSeries, chartKind string) []MemNetSeries {
	out := append([]MemNetSeries(nil), series...)
	sort.SliceStable(out, func(i, j int) bool {
		return memnetLabelRank(out[i].Label) < memnetLabelRank(out[j].Label)
	})
	return out
}

// memnetStackHistogram keeps histogram bars adjacent and ordered by their mean
// value, which for a size/latency distribution is the natural left-to-right.
func memnetStackHistogram(series []MemNetSeries) []MemNetSeries {
	out := append([]MemNetSeries(nil), series...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Mean != out[j].Mean {
			return out[i].Mean < out[j].Mean
		}
		return out[i].Label < out[j].Label
	})
	return out
}

// memnetLabelRank sorts labels with any trailing integer compared numerically,
// so NPU-2 precedes NPU-10 instead of sorting as strings.
func memnetLabelRank(label string) string {
	if label == "" {
		return "0\x00"
	}
	idx := strings.LastIndexAny(label, "-_")
	if idx < 0 || idx == len(label)-1 {
		return "1" + label
	}
	suffix := label[idx+1:]
	n, err := strconv.Atoi(suffix)
	if err != nil {
		return "1" + label
	}
	return "1" + label[:idx] + "\x00" + padInt(n)
}

// padInt zero-pads to a fixed width so lexical order matches numeric order.
func padInt(n int) string {
	digits := strconv.Itoa(n)
	for len(digits) < 6 {
		digits = "0" + digits
	}
	return digits
}
