// Package analytics turns raw cann.metrics.v1 points into windowed statistics.
//
// The previous pipeline handed sampled points straight to the renderer, so a
// gauge was shown as an instantaneous value and a cumulative counter was drawn
// as a rising line. Neither answers "how bad was the tail" or "how many
// operations per second". This package computes, per series and per time
// window:
//
//   - gauges: count/min/max/mean and exact p50/p95/p99
//   - counters: the per-window delta and its rate (a counter must never be
//     averaged; its raw value is a total since start, not a measurement)
//   - histograms: merged buckets, then p50/p95/p99 from the merged distribution
//
// Everything is computed from the raw points, so a percentile is exact within
// the window rather than inferred from a downsampled preview.
package analytics

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"cann-ebpf/internal/metrics"
)

// Options controls windowing, selection and grouping.
type Options struct {
	// Window is the aggregation bucket width. Zero uses one minute.
	Window time.Duration
	// Percentiles to compute. Empty uses 0.50/0.95/0.99.
	Percentiles []float64
	// MetricInclude is a glob over the metric name ("" = all).
	MetricInclude string
	// Source and Device filter a whole dimension ("" = all).
	Source string
	Device string
	// Labels requires every key=value to match.
	Labels map[string]string
	// GroupBy lists dimensions to split by. Recognised values: metric, source,
	// device, window, and any bare label key (e.g. handler).
	GroupBy []string
}

func (o *Options) normalize() {
	if o.Window <= 0 {
		o.Window = time.Minute
	}
	if len(o.Percentiles) == 0 {
		o.Percentiles = []float64{0.50, 0.95, 0.99}
	}
}

// Row is one aggregated window for one series group.
type Row struct {
	WindowStartNS int64 `json:"window_start_ns"`
	WindowEndNS   int64 `json:"window_end_ns"`
	// WindowStartWallNS is the same instant on the wall clock, derived from the
	// first sample's mono/wall pair. Monotonic time starts at boot, so rendering
	// it directly yields 1970 timestamps.
	WindowStartWallNS int64              `json:"window_start_wall_ns,omitempty"`
	Metric            string             `json:"metric"`
	Source            string             `json:"source"`
	Device            string             `json:"device,omitempty"`
	Kind              string             `json:"kind"`
	Unit              string             `json:"unit,omitempty"`
	Group             map[string]string  `json:"group,omitempty"`
	Count             int                `json:"count"`
	Min               float64            `json:"min"`
	Max               float64            `json:"max"`
	Mean              float64            `json:"mean"`
	Percentiles       map[string]float64 `json:"percentiles,omitempty"`
	// Counters only: total increase in the window and its per-second rate.
	Delta   float64 `json:"delta,omitempty"`
	RateSec float64 `json:"rate_per_sec,omitempty"`
	// Resets counts counter resets (value went backwards), which invalidate a
	// naive delta.
	Resets int `json:"resets,omitempty"`
}

type seriesKey struct {
	metric, source, device, kind, unit string
	group                              string
	groupLabels                        map[string]string
}

type bucket struct {
	start, end int64
	wallStart  int64
	values     []float64
	// counters
	first, last float64
	delta       float64
	resets      int
	seen        bool
	// histograms
	hist      *metrics.Histogram
	histMerge bool
}

// Aggregate groups points into windows. Points without a monotonic timestamp
// are skipped: wall-clock-only data cannot be windowed reliably and silently
// mixing clock domains is how reports end up with impossible orderings.
func Aggregate(points []metrics.Point, opts Options) ([]Row, error) {
	opts.normalize()
	if opts.Window <= 0 {
		return nil, fmt.Errorf("analytics: window must be positive")
	}
	windowNS := int64(opts.Window)

	include, err := globMatcher(opts.MetricInclude)
	if err != nil {
		return nil, err
	}

	buckets := map[string]map[int64]*bucket{}
	meta := map[string]seriesKey{}

	for _, point := range points {
		if point.MonoNS <= 0 {
			continue
		}
		if !include(point.Name) {
			continue
		}
		if opts.Source != "" && point.Source != opts.Source {
			continue
		}
		if opts.Device != "" && point.Device != opts.Device {
			continue
		}
		if !labelsMatch(point.Labels, opts.Labels) {
			continue
		}

		key, groupLabels := buildKey(point, opts.GroupBy)
		meta[key] = seriesKey{
			metric: point.Name, source: point.Source, device: point.Device,
			kind: string(point.Kind), unit: point.Unit,
			group:       encodeLabels(groupLabels),
			groupLabels: groupLabels,
		}

		windowStart := point.MonoNS - point.MonoNS%windowNS
		if buckets[key] == nil {
			buckets[key] = map[int64]*bucket{}
		}
		current := buckets[key][windowStart]
		if current == nil {
			current = &bucket{start: windowStart, end: windowStart + windowNS}
			if point.WallNS > 0 {
				current.wallStart = point.WallNS - (point.MonoNS - windowStart)
			}
			buckets[key][windowStart] = current
		}

		switch point.Kind {
		case metrics.KindHistogram:
			if point.Histogram == nil || point.Histogram.Count <= 0 {
				continue
			}
			merged, ok := mergeHistogram(current.hist, point.Histogram, current.histMerge)
			if !ok {
				continue
			}
			current.hist = merged
			current.histMerge = true
			current.values = append(current.values, float64(point.Histogram.Count))
		case metrics.KindCounter:
			if point.Value == nil || !isFinite(*point.Value) {
				continue
			}
			value := *point.Value
			if !current.seen {
				current.first, current.last = value, value
				current.seen = true
			} else {
				if value >= current.last {
					current.delta += value - current.last
				} else {
					// A counter that went backwards was reset (process restart,
					// device recovery). Count the full new value, and record the
					// reset so consumers can tell this window is not comparable.
					current.delta += value
					current.resets++
				}
				current.last = value
			}
			current.values = append(current.values, value)
		default:
			if point.Value == nil || !isFinite(*point.Value) {
				continue
			}
			current.values = append(current.values, *point.Value)
		}
	}

	var rows []Row
	for key, windows := range buckets {
		info := meta[key]
		starts := make([]int64, 0, len(windows))
		for start := range windows {
			starts = append(starts, start)
		}
		sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
		for _, start := range starts {
			row, ok := finalizeRow(info, windows[start], opts)
			if ok {
				rows = append(rows, row)
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].WindowStartNS != rows[j].WindowStartNS {
			return rows[i].WindowStartNS < rows[j].WindowStartNS
		}
		if rows[i].Metric != rows[j].Metric {
			return rows[i].Metric < rows[j].Metric
		}
		return encodeLabels(rows[i].Group) < encodeLabels(rows[j].Group)
	})
	return rows, nil
}

func finalizeRow(info seriesKey, b *bucket, opts Options) (Row, bool) {
	row := Row{
		WindowStartNS: b.start, WindowEndNS: b.end, WindowStartWallNS: b.wallStart,
		Metric: info.metric, Source: info.source, Device: info.device,
		Kind: info.kind, Unit: info.unit, Group: info.groupLabels,
	}
	if info.kind == string(metrics.KindHistogram) {
		if b.hist == nil || b.hist.Count <= 0 {
			return Row{}, false
		}
		row.Count = int(b.hist.Count)
		row.Mean = b.hist.Sum / float64(b.hist.Count)
		row.Percentiles = map[string]float64{}
		for _, p := range opts.Percentiles {
			if value, ok := histogramQuantile(b.hist, p); ok {
				row.Percentiles[formatPercentile(p)] = value
			}
		}
		if len(b.values) > 0 {
			row.Min, row.Max = b.values[0], b.values[0]
			for _, v := range b.values[1:] {
				row.Min = math.Min(row.Min, v)
				row.Max = math.Max(row.Max, v)
			}
		}
		return row, true
	}

	if len(b.values) == 0 {
		return Row{}, false
	}
	row.Count = len(b.values)
	sorted := append([]float64(nil), b.values...)
	sort.Float64s(sorted)
	row.Min, row.Max = sorted[0], sorted[len(sorted)-1]
	row.Mean = mean(sorted)
	row.Percentiles = make(map[string]float64, len(opts.Percentiles))
	for _, p := range opts.Percentiles {
		row.Percentiles[formatPercentile(p)] = quantileSorted(sorted, p)
	}

	if info.kind == string(metrics.KindCounter) {
		row.Delta = b.delta
		row.Resets = b.resets
		seconds := float64(b.end-b.start) / float64(time.Second)
		if seconds > 0 {
			row.RateSec = b.delta / seconds
		}
		// For a counter the raw value's percentiles describe the total since
		// start, which is meaningless for a window; drop them so no caller can
		// mistake them for a per-window distribution.
		row.Percentiles = nil
		row.Mean = 0
		row.Min, row.Max = 0, 0
	}
	return row, true
}

func quantileSorted(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	position := p * float64(len(sorted)-1)
	lower := int(math.Floor(position))
	upper := int(math.Ceil(position))
	if lower == upper {
		return sorted[lower]
	}
	weight := position - float64(lower)
	return sorted[lower]*(1-weight) + sorted[upper]*weight
}

func mean(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sum := 0.0
	for _, value := range values {
		sum += value
	}
	return sum / float64(len(values))
}

// mergeHistogram adds a point histogram into the accumulator. Cumulative
// histograms are converted to per-window counts first, so summing two snapshots
// does not double count.
func mergeHistogram(current, addition *metrics.Histogram, _ bool) (*metrics.Histogram, bool) {
	if addition == nil || len(addition.Buckets) == 0 || len(addition.Counts) != len(addition.Buckets) {
		return nil, false
	}
	if current == nil {
		clone := &metrics.Histogram{
			Buckets: append([]float64(nil), addition.Buckets...),
			Counts:  append([]int64(nil), addition.Counts...),
			Sum:     addition.Sum, Count: addition.Count,
			Cumulative: addition.Cumulative,
		}
		return clone, true
	}
	if len(current.Buckets) != len(addition.Buckets) {
		return nil, false
	}
	// A cumulative histogram is a running total since process start, so two
	// snapshots cannot be added -- that would count every earlier sample again.
	// Keep the newest snapshot instead; its percentiles describe the whole
	// lifetime, which is what a cumulative source can honestly provide.
	if addition.Cumulative {
		return &metrics.Histogram{
			Buckets: append([]float64(nil), addition.Buckets...),
			Counts:  append([]int64(nil), addition.Counts...),
			Sum:     addition.Sum, Count: addition.Count, Cumulative: true,
		}, true
	}
	if current.Cumulative {
		return nil, false
	}
	for i := range addition.Counts {
		if addition.Counts[i] > 0 {
			current.Counts[i] += addition.Counts[i]
		}
	}
	current.Sum += addition.Sum
	current.Count += addition.Count
	return current, true
}

func histogramQuantile(h *metrics.Histogram, percentile float64) (float64, bool) {
	if h == nil || len(h.Buckets) == 0 || len(h.Counts) == 0 || h.Count <= 0 {
		return 0, false
	}
	target := percentile * float64(h.Count)
	previousCount := int64(0)
	previousBound := 0.0
	for i := range h.Buckets {
		count := h.Counts[i]
		if !h.Cumulative {
			count += previousCount
		}
		if float64(count) >= target {
			if count == previousCount {
				return h.Buckets[i], true
			}
			fraction := (target - float64(previousCount)) / float64(count-previousCount)
			return previousBound + fraction*(h.Buckets[i]-previousBound), true
		}
		previousCount = count
		previousBound = h.Buckets[i]
	}
	return h.Buckets[len(h.Buckets)-1], true
}

func buildKey(point metrics.Point, groupBy []string) (string, map[string]string) {
	if len(groupBy) == 0 {
		// No grouping requested: surface every label so the output is not
		// silently coarser than the data.
		labels := map[string]string{}
		for key, value := range point.Labels {
			labels[key] = value
		}
		return metrics.SeriesKey(point), labels
	}
	labels := map[string]string{}
	parts := make([]string, 0, len(groupBy))
	for _, dimension := range groupBy {
		switch dimension {
		case "", "metric":
			parts = append(parts, "metric="+point.Name)
		case "source":
			parts = append(parts, "source="+point.Source)
		case "device":
			parts = append(parts, "device="+point.Device)
		case "window":
			// grouping by window is implicit; the window is always the bucket
		default:
			value := point.Labels[dimension]
			parts = append(parts, dimension+"="+value)
			labels[dimension] = value
		}
	}
	_ = parts
	// The series identity must be the FULL label set. Keying only on
	// metric+source+device merges e.g. the seven HCCS lanes of one card into a
	// single series, which shows up as bogus counter resets and impossible
	// deltas. GroupBy therefore only selects which labels are surfaced in the
	// output; it never merges distinct series.
	key := metrics.SeriesKey(point)
	return key, labels
}

func encodeLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+labels[key])
	}
	return strings.Join(parts, ",")
}

func labelsMatch(labels, want map[string]string) bool {
	for key, value := range want {
		if labels[key] != value {
			return false
		}
	}
	return true
}

func formatPercentile(p float64) string {
	return fmt.Sprintf("p%g", p*100)
}

func isFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// globMatcher supports the "*" wildcard only; anything else is a literal. A
// full regexp would invite accidental matches on metric names.
func globMatcher(pattern string) (func(string) bool, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return func(string) bool { return true }, nil
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return func(name string) bool { return name == pattern }, nil
	}
	return func(name string) bool {
		remainder := name
		for i, part := range parts {
			if part == "" {
				continue
			}
			index := strings.Index(remainder, part)
			if index < 0 {
				return false
			}
			if i == 0 && index != 0 {
				return false
			}
			remainder = remainder[index+len(part):]
		}
		if last := parts[len(parts)-1]; last != "" {
			return strings.HasSuffix(name, last)
		}
		return true
	}, nil
}
