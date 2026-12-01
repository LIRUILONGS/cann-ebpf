package report

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"cann-ebpf/internal/metrics"
)

// MetricsData is the report-facing, downsampled metrics view. Raw metrics
// remain in metrics.jsonl; this type is derived and read-only.
type MetricsData struct {
	Path            string         `json:"-"`
	Available       bool           `json:"available"`
	Reason          string         `json:"reason,omitempty"`
	Samples         int            `json:"samples"`
	Sources         []string       `json:"sources"`
	IntervalMS      float64        `json:"interval_ms"`
	Series          []MetricSeries `json:"series"`
	Stats           []MetricStat   `json:"stats"`
	Warnings        []string       `json:"warnings"`
	Coverage        float64        `json:"coverage"`
	ClockQuality    string         `json:"clock_quality"`
	MetaSeries      int            `json:"meta_series,omitempty"`
	ProjectedSeries int            `json:"projected_series,omitempty"`
	FilteredSeries  int            `json:"filtered_series,omitempty"`
	EligibleSeries  int            `json:"eligible_series,omitempty"`
	RenderedSeries  int            `json:"rendered_series,omitempty"`
	TruncatedSeries int            `json:"truncated_series,omitempty"`
	SeriesLimit     int            `json:"series_limit,omitempty"`
	StartNS         int64          `json:"-"`
	EndNS           int64          `json:"-"`
}

// MetricSeries is a columnar series so embedded HTML stays compact.
type MetricSeries struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Kind           string            `json:"kind"`
	Unit           string            `json:"unit"`
	Source         string            `json:"source"`
	Device         string            `json:"device,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	T              []float64         `json:"t"`
	V              []float64         `json:"v"`
	Count          int               `json:"count"`
	Downsampled    bool              `json:"downsampled"`
	OriginalPoints int               `json:"original_points"`
}

// MetricStat is a compact statistical summary for one emitted series. It is
// computed from the raw points before downsampling. First and Last are the
// first and last observed values, not timestamps. Rate fields are populated
// for counters only and are expressed per second.
type MetricStat struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Kind     string  `json:"kind"`
	Unit     string  `json:"unit"`
	Source   string  `json:"source"`
	Device   string  `json:"device,omitempty"`
	Points   int     `json:"points"`
	First    float64 `json:"first"`
	Last     float64 `json:"last"`
	Min      float64 `json:"min"`
	Max      float64 `json:"max"`
	Mean     float64 `json:"mean"`
	P50      float64 `json:"p50"`
	P95      float64 `json:"p95"`
	P99      float64 `json:"p99"`
	RateLast float64 `json:"rate_last"`
	RateMean float64 `json:"rate_mean"`
}

// MetricsOptions controls the report-side metrics projection. Raw JSONL is
// never modified; downsampling only affects the embedded HTML payload.
type MetricsOptions struct {
	WindowStartNS     int64
	WindowStartWallNS int64
	WindowEndWallNS   int64
	MaxPoints         int
	MaxSeries         int
}

func (o *MetricsOptions) normalize() {
	if o.MaxPoints <= 0 {
		o.MaxPoints = 2000
	}
	// 128 rather than 64: the mem/IOMMU/net expansion adds ~40 named series, and
	// most of them are per-device (8 cards) or per-pid. Truncating at 64 silently
	// drops the IOVA series that carry the whole finding.
	if o.MaxSeries <= 0 {
		o.MaxSeries = 128
	}
}

type metricPoint struct {
	T float64
	V float64
}

type metricSeriesAgg struct {
	point      metrics.Point
	percentile float64
	points     []metricPoint
}

// LoadMetrics reads metrics.jsonl plus an optional metrics.meta.json sidecar
// and projects it into the compact, column-oriented report model.
func LoadMetrics(path string, opts MetricsOptions) (*MetricsData, error) {
	opts.normalize()
	points, err := metrics.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read metrics: %w", err)
	}
	data := &MetricsData{
		Path:         path,
		Available:    false,
		Sources:      []string{},
		Series:       []MetricSeries{},
		Stats:        []MetricStat{},
		Warnings:     []string{},
		ClockQuality: "mono",
	}
	if len(points) == 0 {
		data.Reason = "no metrics points"
		return data, nil
	}
	for _, point := range points {
		if point.MonoNS <= 0 {
			data.ClockQuality = "wall_only"
			break
		}
	}
	startNS, endNS := points[0].MonoNS, points[0].MonoNS
	for _, point := range points[1:] {
		if point.MonoNS < startNS {
			startNS = point.MonoNS
		}
		if point.MonoNS > endNS {
			endNS = point.MonoNS
		}
	}
	baseNS := opts.WindowStartNS
	if baseNS <= 0 || baseNS > startNS {
		baseNS = startNS
	}
	data.StartNS, data.EndNS = startNS, endNS
	data.Samples = len(points)
	data.SeriesLimit = opts.MaxSeries

	metaPath := filepath.Join(filepath.Dir(path), "metrics.meta.json")
	if meta, err := readMetricsMeta(metaPath); err == nil {
		data.IntervalMS = meta.IntervalMS
		data.MetaSeries = len(meta.Series)
		if len(meta.Sources) > 0 {
			data.Sources = append([]string(nil), meta.Sources...)
		}
		data.Warnings = append(data.Warnings, meta.Warnings...)
	} else if !os.IsNotExist(err) {
		data.Warnings = append(data.Warnings, "metrics.meta.json 读取失败："+err.Error())
	}

	bySeries := map[string]*metricSeriesAgg{}
	prevHistogram := map[string]*metrics.Histogram{}
	// Series whose labels were collapsed must have duplicate timestamps merged.
	collapsed := map[string]bool{}
	for _, point := range points {
		key, wasCollapsed := reportSeriesKey(point)
		if wasCollapsed {
			collapsed[key] = true
		}
		t := float64(point.MonoNS-baseNS) / 1e6
		if t < 0 {
			t = 0
		}
		inWindow := metricPointInWindow(point, opts)
		switch point.Kind {
		case metrics.KindGauge, metrics.KindCounter:
			if !inWindow {
				continue
			}
			agg := bySeries[key]
			if agg == nil {
				agg = &metricSeriesAgg{point: point}
				bySeries[key] = agg
			}
			if point.Value == nil || math.IsNaN(*point.Value) || math.IsInf(*point.Value, 0) {
				continue
			}
			agg.points = append(agg.points, metricPoint{T: t, V: *point.Value})
		case metrics.KindHistogram:
			previous := prevHistogram[key]
			prevHistogram[key] = point.Histogram
			// Prometheus histograms are cumulative since process start. The
			// first snapshot has no preceding boundary, so it cannot describe
			// a request window. Emit only deltas between two snapshots; a
			// reset/layout change also yields no window value.
			if previous == nil {
				continue
			}
			if !inWindow {
				continue
			}
			histogram, ok := subtractHistogram(point.Histogram, previous)
			if !ok || histogram == nil || histogram.Count <= 0 {
				continue
			}
			for _, percentile := range []float64{0.50, 0.95, 0.99} {
				value, ok := histogramQuantile(histogram, percentile)
				if !ok {
					continue
				}
				aggKey := histogramSeriesKey(key, percentile)
				agg := bySeries[aggKey]
				if agg == nil {
					agg = &metricSeriesAgg{point: point, percentile: percentile}
					bySeries[aggKey] = agg
				}
				agg.points = append(agg.points, metricPoint{T: t, V: value})
			}
		}
	}

	for key := range collapsed {
		agg := bySeries[key]
		if agg == nil {
			continue
		}
		agg.points = coalescePoints(agg.points, agg.point.Kind)
	}

	sourceSet := map[string]struct{}{}
	keys := make([]string, 0, len(bySeries))
	for key := range bySeries {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		left, right := bySeries[keys[i]].point, bySeries[keys[j]].point
		if metricPriority(left.Name) != metricPriority(right.Name) {
			return metricPriority(left.Name) < metricPriority(right.Name)
		}
		return keys[i] < keys[j]
	})
	data.ProjectedSeries = len(keys)
	eligible := keys[:0]
	for _, key := range keys {
		agg := bySeries[key]
		if agg == nil || len(agg.points) == 0 {
			continue
		}
		if isContextOnlyMetric(agg.point.Name) {
			data.FilteredSeries++
			continue
		}
		eligible = append(eligible, key)
	}
	keys = eligible
	data.EligibleSeries = len(keys)
	if len(keys) > opts.MaxSeries {
		data.TruncatedSeries = len(keys) - opts.MaxSeries
		// Truncate fairly across sources. A plain head-of-list cut silently
		// dropped every msprof series because driver-ebpf alone filled the
		// budget, so a whole device-side source vanished from the report while
		// the run looked complete.
		keys = fairTruncate(keys, bySeries, opts.MaxSeries)
		total := map[string]int{}
		kept := map[string]int{}
		for _, key := range eligible {
			total[bySeries[key].point.Source]++
		}
		for _, key := range keys {
			kept[bySeries[key].point.Source]++
		}
		dropped := map[string]int{}
		for source, count := range total {
			if count > kept[source] {
				dropped[source] = count - kept[source]
			}
		}
		data.Warnings = append(data.Warnings, fmt.Sprintf(
			"metrics series 数量 %d 超过上限 %d，已按来源公平截断 %d；另有 %d 个 `_created`/`_info` 仅保留在原始 metrics.jsonl，不进入图表",
			data.EligibleSeries, opts.MaxSeries, data.TruncatedSeries, data.FilteredSeries))
		for source, count := range dropped {
			if count > 0 {
				data.Warnings = append(data.Warnings, fmt.Sprintf(
					"source %s 有 %d 条序列因上限未进入图表（原始数据仍在 metrics.jsonl）", source, count))
			}
		}
	}
	for _, key := range keys {
		agg := bySeries[key]
		if len(agg.points) == 0 {
			continue
		}
		sort.Slice(agg.points, func(i, j int) bool { return agg.points[i].T < agg.points[j].T })
		series := MetricSeries{
			ID:             key,
			Name:           agg.point.Name,
			Kind:           string(agg.point.Kind),
			Unit:           agg.point.Unit,
			Source:         agg.point.Source,
			Device:         agg.point.Device,
			Labels:         agg.point.Labels,
			OriginalPoints: len(agg.points),
			Count:          len(agg.points),
		}
		if agg.point.Kind == metrics.KindHistogram {
			series.Name += histogramPercentileSuffix(agg.percentile)
		}
		stat := computeMetricStat(series, agg.points)
		pointsOut, downsampled := downsampleMetricPoints(agg.points, opts.MaxPoints)
		series.T = make([]float64, len(pointsOut))
		series.V = make([]float64, len(pointsOut))
		for i, point := range pointsOut {
			series.T[i] = point.T
			series.V[i] = point.V
		}
		series.Count = len(series.T)
		series.Downsampled = downsampled
		data.Series = append(data.Series, series)
		data.Stats = append(data.Stats, stat)
		sourceSet[agg.point.Source] = struct{}{}
	}
	if len(data.Sources) == 0 {
		for source := range sourceSet {
			data.Sources = append(data.Sources, source)
		}
		sort.Strings(data.Sources)
	}
	if len(data.Series) == 0 {
		data.Reason = "no usable metric series"
		return data, nil
	}
	data.RenderedSeries = len(data.Series)
	if data.TruncatedSeries == 0 && data.EligibleSeries > data.RenderedSeries {
		data.TruncatedSeries = data.EligibleSeries - data.RenderedSeries
	}
	data.Available = true
	if data.IntervalMS <= 0 {
		data.IntervalMS = estimateIntervalMS(data.Series)
	}
	data.Coverage = estimateCoverage(data.Series, data.IntervalMS, float64(endNS-startNS)/1e6)
	return data, nil
}

// isContextOnlyMetric identifies Prometheus metadata series that describe a
// process creation timestamp or an info/configuration label set. They remain
// in metrics.jsonl as raw evidence; only the embedded chart projection drops
// them. Plotting them as performance curves creates misleading flat lines.
func isContextOnlyMetric(name string) bool {
	normalized := strings.ToLower(strings.TrimSpace(name))
	return strings.HasSuffix(normalized, "_created") || strings.HasSuffix(normalized, "_info")
}

func metricPointInWindow(point metrics.Point, opts MetricsOptions) bool {
	if opts.WindowStartWallNS > 0 && point.WallNS < opts.WindowStartWallNS {
		return false
	}
	if opts.WindowEndWallNS > 0 && point.WallNS > opts.WindowEndWallNS {
		return false
	}
	return true
}

func readMetricsMeta(path string) (metrics.Meta, error) {
	var meta metrics.Meta
	raw, err := os.ReadFile(path)
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, err
	}
	if meta.Schema != "" && meta.Schema != metrics.MetaSchemaV1 {
		return meta, fmt.Errorf("unexpected meta schema %q", meta.Schema)
	}
	return meta, nil
}

func histogramSeriesKey(base string, percentile float64) string {
	return base + "|" + histogramPercentileSuffix(percentile)
}

func histogramPercentileSuffix(percentile float64) string {
	switch percentile {
	case 0.50:
		return ":p50"
	case 0.95:
		return ":p95"
	case 0.99:
		return ":p99"
	default:
		return fmt.Sprintf(":p%g", percentile*100)
	}
}

func histogramQuantile(h *metrics.Histogram, percentile float64) (float64, bool) {
	if h == nil || h.Count <= 0 || len(h.Buckets) == 0 || len(h.Counts) == 0 {
		return 0, false
	}
	if percentile <= 0 || percentile >= 1 {
		return 0, false
	}
	counts := make([]int64, len(h.Counts))
	if h.Cumulative {
		copy(counts, h.Counts)
	} else {
		var running int64
		for i, count := range h.Counts {
			running += count
			counts[i] = running
		}
	}
	target := percentile * float64(h.Count)
	prevBound, prevCount := 0.0, int64(0)
	for i, bound := range h.Buckets {
		count := counts[i]
		if float64(count) >= target {
			if count == prevCount {
				return bound, true
			}
			ratio := (target - float64(prevCount)) / float64(count-prevCount)
			return prevBound + ratio*(bound-prevBound), true
		}
		prevBound, prevCount = bound, count
	}
	return h.Buckets[len(h.Buckets)-1], true
}

// subtractHistogram returns the requests observed between two cumulative
// Prometheus histogram snapshots. A reset, a bucket-layout change, or a
// negative delta returns false so the caller can fall back to the raw snapshot
// instead of fabricating a window value.
func subtractHistogram(current, previous *metrics.Histogram) (*metrics.Histogram, bool) {
	if current == nil || previous == nil || len(current.Buckets) != len(previous.Buckets) || len(current.Counts) != len(previous.Counts) {
		return nil, false
	}
	for i := range current.Buckets {
		if current.Buckets[i] != previous.Buckets[i] {
			return nil, false
		}
	}
	counts := make([]int64, len(current.Counts))
	for i := range current.Counts {
		delta := current.Counts[i] - previous.Counts[i]
		if delta < 0 {
			return nil, false
		}
		counts[i] = delta
	}
	count := current.Count - previous.Count
	sum := current.Sum - previous.Sum
	if count < 0 || sum < 0 {
		return nil, false
	}
	return &metrics.Histogram{
		Buckets:    append([]float64(nil), current.Buckets...),
		Counts:     counts,
		Sum:        sum,
		Count:      count,
		Cumulative: current.Cumulative,
	}, true
}

func downsampleMetricPoints(points []metricPoint, maxPoints int) ([]metricPoint, bool) {
	if len(points) <= maxPoints {
		return points, false
	}
	buckets := maxPoints / 2
	if buckets < 1 {
		buckets = 1
	}
	out := make([]metricPoint, 0, maxPoints)
	for bucket := 0; bucket < buckets; bucket++ {
		start := bucket * len(points) / buckets
		end := (bucket + 1) * len(points) / buckets
		if end <= start {
			continue
		}
		minIndex, maxIndex := start, start
		for i := start + 1; i < end; i++ {
			if points[i].V < points[minIndex].V {
				minIndex = i
			}
			if points[i].V > points[maxIndex].V {
				maxIndex = i
			}
		}
		if minIndex <= maxIndex {
			out = append(out, points[minIndex])
			if maxIndex != minIndex {
				out = append(out, points[maxIndex])
			}
		} else {
			out = append(out, points[maxIndex], points[minIndex])
		}
	}
	if len(out) > maxPoints {
		out = out[:maxPoints]
	}
	return out, true
}

// computeMetricStat derives stats from the raw, sorted series points. The
// caller computes this before downsampling so percentiles are not distorted
// by the display projection.
func computeMetricStat(series MetricSeries, points []metricPoint) MetricStat {
	stat := MetricStat{
		ID:     series.ID,
		Name:   series.Name,
		Kind:   series.Kind,
		Unit:   series.Unit,
		Source: series.Source,
		Device: series.Device,
	}
	if len(points) == 0 {
		return stat
	}
	values := make([]float64, len(points))
	var sum float64
	for i, point := range points {
		values[i] = point.V
		sum += point.V
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	stat.Points = len(points)
	stat.First = points[0].V
	stat.Last = points[len(points)-1].V
	stat.Min = sorted[0]
	stat.Max = sorted[len(sorted)-1]
	stat.Mean = sum / float64(len(points))
	stat.P50 = metricPercentile(sorted, 0.50)
	stat.P95 = metricPercentile(sorted, 0.95)
	stat.P99 = metricPercentile(sorted, 0.99)
	if series.Kind == string(metrics.KindCounter) {
		stat.RateLast, stat.RateMean = counterRates(points)
	}
	return stat
}

// metricPercentile uses the same nearest-rank definition as the span report
// percentiles so metric and trace summaries agree.
func metricPercentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	index := int(math.Ceil(p*float64(len(sorted)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

// counterRates returns per-second rates for a counter. Counter resets are not
// interpreted as negative rates: RateMean sums positive deltas over the valid
// observed time, and RateLast is zero when the final valid delta is not
// positive.
func counterRates(points []metricPoint) (rateLast, rateMean float64) {
	if len(points) < 2 {
		return 0, 0
	}
	var positiveDelta, validSeconds float64
	var lastRate float64
	for i := 1; i < len(points); i++ {
		deltaSeconds := (points[i].T - points[i-1].T) / 1000
		if deltaSeconds <= 0 {
			continue
		}
		validSeconds += deltaSeconds
		delta := points[i].V - points[i-1].V
		if delta > 0 {
			positiveDelta += delta
			lastRate = delta / deltaSeconds
		} else {
			lastRate = 0
		}
	}
	if validSeconds > 0 {
		rateMean = positiveDelta / validSeconds
	}
	return lastRate, rateMean
}

func metricPriority(name string) int {
	lower := strings.ToLower(name)
	prefixes := []string{
		"orinfer_requests_running", "orinfer_requests_waiting",
		"orinfer_request_time_to_first_token", "orinfer_request_latency",
		"orinfer_generated_tokens", "orinfer_prompt_tokens",
		// --- P0: the IOVA / memcpy amplification story (charts 1-5) ---
		// These must outrank HBM water level: a card at 89% HBM is the
		// chronic state, while the small-packet IOMMU amplification is the
		// finding that explains the latency. Order within the group follows
		// evidence strength (histograms and ratios before raw counters).
		"npu_memcpy_size_bytes_bucket", "npu_memcpy_small_pkg_ratio",
		"npu_iova_alloc_size_bytes_bucket", "npu_iova_rcache_hit_ratio",
		"npu_iova_slowpath_ratio", "npu_iova_leak_ratio",
		"npu_iova_alloc_latency_ns", "npu_dma_map_per_memcpy",
		// --- P1: allocation mode and rate (charts 6-10) ---
		"npu_memcpy_ops_total", "npu_memcpy_bytes_total",
		"npu_iova_alloc_ops_total", "npu_iova_fastpath_total",
		"npu_iova_slowpath_total", "npu_iova_free_total",
		"npu_iova_rcache_get_total", "npu_iova_rcache_miss_total",
		"npu_iova_rcache_insert_total", "npu_dma_map_ops_total",
		"npu_hal_alloc_size_bytes_bucket", "npu_hal_alloc_latency_ns",
		"npu_hal_alloc_ops_total", "npu_hal_alloc_bytes_total",
		"npu_acl_alloc_ops_total", "npu_acl_alloc_fail_total", "npu_acl_free_ops_total",
		"npu_devmm_alloc_pages_total", "npu_devmm_alloc_huge_total",
		"npu_svm_map_bytes_total",
		// --- P3: probe self-health must stay visible (chart 15) ---
		"npu_mem_observability_ok", "npu_mem_probe_entries_total",
		"npu_mem_probe_dropped_total", "npu_mem_probe_missing_inflight",
		"npu_tcp_retrans_ratio", "npu_tcp_retrans_total", "npu_tcp_loss_total",
		"npu_tcp_send_ops_total", "npu_tcp_send_bytes_total",
		"npu_tcp_send_size_bytes_bucket", "npu_tcp_recv_ops_total",
		"npu_dev_xmit_ops_total",
		// --- P2: resource water level (charts 11-13) ---
		"npu_hbm_headroom_bytes", "npu_hbm_used", "npu_hbm_bw", "npu_hbm_bandwidth",
		"npu_hbm_proc_bytes", "npu_hbm_temp", "npu_hbm_free", "npu_hbm_total",
		"npu_hbm",
		"npu_aicore", "npu_ai_core", "npu_power", "npu_temperature",
		"npu_aivector", "npu_ai_vector_core", "npu_aicpu", "npu_ctrlcpu", "npu_vectorcore",
		"npu_soc", "npu_ndie", "npu_sfp", "npu_voltage", "npu_pcie",
		"npu_hccs", "npu_health", "npu_process_memory", "npu_topology", "npu_device_cpu",
		"npu_platform",
		"vllm_requests_running", "vllm_requests_waiting", "vllm_kv_cache", "vllm_gpu_cache",
		"vllm:num_requests_running", "vllm:num_requests_waiting",
		"vllm:kv_cache_usage_perc", "vllm:gpu_cache_usage_perc",
		"vllm:time_to_first_token_seconds", "vllm:e2e_request_latency_seconds",
		"vllm:request_prompt_tokens", "vllm:request_generation_tokens",
		"cann_p95", "cann_latency",
	}
	for i, prefix := range prefixes {
		if strings.HasPrefix(lower, prefix) {
			return i
		}
	}
	return len(prefixes) + 1
}

func estimateIntervalMS(series []MetricSeries) float64 {
	for _, item := range series {
		if len(item.T) < 2 {
			continue
		}
		diffs := make([]float64, 0, len(item.T)-1)
		for i := 1; i < len(item.T); i++ {
			if delta := item.T[i] - item.T[i-1]; delta > 0 {
				diffs = append(diffs, delta)
			}
		}
		if len(diffs) == 0 {
			continue
		}
		sort.Float64s(diffs)
		return diffs[len(diffs)/2]
	}
	return 0
}

func estimateCoverage(series []MetricSeries, intervalMS, durationMS float64) float64 {
	if intervalMS <= 0 || durationMS <= 0 {
		return 1
	}
	expected := durationMS/intervalMS + 1
	if expected <= 0 {
		return 1
	}
	actual := 0
	for _, item := range series {
		if len(item.T) > actual {
			actual = len(item.T)
		}
	}
	coverage := float64(actual) / expected
	if coverage > 1 {
		return 1
	}
	if coverage < 0 {
		return 0
	}
	return coverage
}

// fairTruncate keeps the priority order but reserves a share for every source,
// so no source disappears entirely. Within a source, higher priority wins.
//
// Order: take one series from each source in turn (in the original, priority
// sorted order), then fill the remaining budget in plain priority order.
func fairTruncate(keys []string, bySeries map[string]*metricSeriesAgg, limit int) []string {
	if limit <= 0 || len(keys) <= limit {
		return keys
	}
	bySource := map[string][]string{}
	sourceOrder := make([]string, 0, 8)
	for _, key := range keys {
		source := bySeries[key].point.Source
		if _, seen := bySource[source]; !seen {
			sourceOrder = append(sourceOrder, source)
		}
		bySource[source] = append(bySource[source], key)
	}
	chosen := make(map[string]bool, limit)
	out := make([]string, 0, limit)
	// Round-robin first: guarantees each source at least one series.
	for round := 0; len(out) < limit; round++ {
		progressed := false
		for _, source := range sourceOrder {
			if round >= len(bySource[source]) {
				continue
			}
			if len(out) >= limit {
				break
			}
			key := bySource[source][round]
			if chosen[key] {
				continue
			}
			chosen[key] = true
			out = append(out, key)
			progressed = true
		}
		if !progressed {
			break
		}
	}
	// Then fill in strict priority order with whatever remains.
	if len(out) < limit {
		for _, key := range keys {
			if len(out) >= limit {
				break
			}
			if chosen[key] {
				continue
			}
			chosen[key] = true
			out = append(out, key)
		}
	}
	// Restore priority order for deterministic rendering.
	ordered := make([]string, 0, len(out))
	seen := make(map[string]bool, len(out))
	for _, key := range keys {
		if chosen[key] && !seen[key] {
			seen[key] = true
			ordered = append(ordered, key)
		}
	}
	return ordered
}
