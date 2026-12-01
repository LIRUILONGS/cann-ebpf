package report

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"cann-ebpf/internal/runlog"
)

// MemcpyDirectionRow aggregates the memcpy-family spans by copy direction.
//
// The direction comes from runlog.Span.MemcpyKind (0=h2h, 1=h2d, 2=d2h, 3=d2d)
// and the byte total from SizeBytes. Both pointers are set only for
// aclrtMemcpyAsync / rtMemcpyAsync; a nil SizeBytes means the size was not
// captured, which must never be treated as a zero-byte copy.
type MemcpyDirectionRow struct {
	Direction  string  `json:"direction"`
	Count      int     `json:"count"`
	Bytes      int64   `json:"bytes"`
	DurationMS float64 `json:"duration_ms"`
}

// HccsResetRow is the per-device count of npu_hccs_counter_reset_total events.
// A reset means a monotonic HCCS lane counter went backwards, so the delta for
// that interval is meaningless; counting it explicitly keeps the rate honest.
type HccsResetRow struct {
	Device string `json:"device"`
	Count  int    `json:"count"`
}

// DriverDoorbellRow is one handler's doorbell or submit counter. Metric is
// "doorbell" (npu_task_doorbell_total) or "submit" (npu_task_submit_total).
type DriverDoorbellRow struct {
	Metric  string  `json:"metric"`
	Handler string  `json:"handler"`
	Count   int64   `json:"count"`
	Rate    float64 `json:"rate_per_second"`
}

// memcpyDirectionName maps the probe's memcpy_kind encoding to a stable label.
func memcpyDirectionName(kind int32) string {
	switch kind {
	case 0:
		return "H2H"
	case 1:
		return "H2D"
	case 2:
		return "D2H"
	case 3:
		return "D2D"
	default:
		return "kind " + strconv.Itoa(int(kind))
	}
}

// isMemcpySpan reports whether the function is one whose span carries
// size_bytes / memcpy_kind.
func isMemcpySpan(function string) bool {
	return function == "aclrtMemcpyAsync" || function == "rtMemcpyAsync"
}

// buildMemcpyDirections sums count / bytes / duration per copy direction.
//
// Spans without a MemcpyKind cannot be assigned a direction and are skipped
// entirely. Spans with a MemcpyKind but a nil SizeBytes still count as a call
// and contribute their duration, but add nothing to the byte total — an
// unknown size is not zero bytes.
func buildMemcpyDirections(spans []runlog.Span) []MemcpyDirectionRow {
	type agg struct {
		count    int
		bytes    int64
		duration int64
	}
	byKind := map[int32]*agg{}
	for _, span := range spans {
		if !isMemcpySpan(span.Function) || span.MemcpyKind == nil {
			continue
		}
		kind := *span.MemcpyKind
		entry := byKind[kind]
		if entry == nil {
			entry = &agg{}
			byKind[kind] = entry
		}
		entry.count++
		entry.duration += spanDurationNS(span)
		if span.SizeBytes != nil {
			entry.bytes += *span.SizeBytes
		}
	}
	if len(byKind) == 0 {
		return nil
	}
	kinds := make([]int32, 0, len(byKind))
	for kind := range byKind {
		kinds = append(kinds, kind)
	}
	sort.Slice(kinds, func(i, j int) bool { return kinds[i] < kinds[j] })
	rows := make([]MemcpyDirectionRow, 0, len(kinds))
	for _, kind := range kinds {
		entry := byKind[kind]
		rows = append(rows, MemcpyDirectionRow{
			Direction:  memcpyDirectionName(kind),
			Count:      entry.count,
			Bytes:      entry.bytes,
			DurationMS: float64(entry.duration) / 1e6,
		})
	}
	return rows
}

// buildHccsResets sums npu_hccs_counter_reset_total by device.
//
// The npu-smi source writes one point whose value is 1 each time it observes a
// lane counter going backwards, so a series' total event count is the sum of
// its observed values. Different lanes/metrics on the same device are folded
// together; the panel answers "how many resets on this device".
func buildHccsResets(m *MetricsData) []HccsResetRow {
	if m == nil {
		return nil
	}
	const resetMetric = "npu_hccs_counter_reset_total"
	byDevice := map[string]int{}
	for _, series := range m.Series {
		if series.Name != resetMetric {
			continue
		}
		device := strings.TrimSpace(series.Labels["device"])
		if device == "" {
			device = strings.TrimSpace(series.Device)
		}
		if device == "" {
			device = "(unknown)"
		}
		var count int
		for _, value := range series.V {
			if value > 0 {
				count += int(math.Round(value))
			}
		}
		byDevice[device] += count
	}
	if len(byDevice) == 0 {
		return nil
	}
	rows := make([]HccsResetRow, 0, len(byDevice))
	for device, count := range byDevice {
		rows = append(rows, HccsResetRow{Device: device, Count: count})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Count == rows[j].Count {
			return rows[i].Device < rows[j].Device
		}
		return rows[i].Count > rows[j].Count
	})
	return rows
}

// buildDriverDoorbells lists the doorbell and submit handlers and returns the
// aggregate doorbell/submit rate ratio.
//
// The counters are cumulative, so per-series rates come from the sum of
// positive deltas over the observed window; Count is that same observed
// increase (how many calls happened inside the window, not a lifetime total).
// A zero submit rate makes the ratio undefined and is reported as 0 so the
// caller can hide it rather than print +Inf.
func buildDriverDoorbells(m *MetricsData) ([]DriverDoorbellRow, float64) {
	if m == nil {
		return nil, 0
	}
	type bucket struct {
		count int64
		rate  float64
	}
	byHandler := map[string]map[string]*bucket{
		"doorbell": {},
		"submit":   {},
	}
	var doorbellRate, submitRate float64
	for _, series := range m.Series {
		var metric string
		switch series.Name {
		case "npu_task_doorbell_total":
			metric = "doorbell"
		case "npu_task_submit_total":
			metric = "submit"
		default:
			continue
		}
		handler := strings.TrimSpace(series.Labels["handler"])
		if handler == "" {
			handler = "(unknown)"
		}
		count, rate := seriesObservedIncrease(series)
		entry := byHandler[metric][handler]
		if entry == nil {
			entry = &bucket{}
			byHandler[metric][handler] = entry
		}
		entry.count += count
		entry.rate += rate
		if metric == "doorbell" {
			doorbellRate += rate
		} else {
			submitRate += rate
		}
	}
	rows := make([]DriverDoorbellRow, 0, len(byHandler["doorbell"])+len(byHandler["submit"]))
	for _, metric := range []string{"doorbell", "submit"} {
		handlers := make([]string, 0, len(byHandler[metric]))
		for handler := range byHandler[metric] {
			handlers = append(handlers, handler)
		}
		sort.Slice(handlers, func(i, j int) bool {
			left, right := byHandler[metric][handlers[i]], byHandler[metric][handlers[j]]
			if left.rate == right.rate {
				return handlers[i] < handlers[j]
			}
			return left.rate > right.rate
		})
		for _, handler := range handlers {
			entry := byHandler[metric][handler]
			rows = append(rows, DriverDoorbellRow{
				Metric: metric, Handler: handler, Count: entry.count, Rate: entry.rate,
			})
		}
	}
	if len(rows) == 0 {
		return nil, 0
	}
	ratio := 0.0
	if submitRate > 0 {
		ratio = doorbellRate / submitRate
	}
	return rows, ratio
}

// seriesObservedIncrease returns the cumulative increase and the per-second
// rate for one counter series. It mirrors counterRates: resets (negative
// deltas) do not count as negative traffic, and time is taken only from
// positive intervals.
func seriesObservedIncrease(series MetricSeries) (int64, float64) {
	if len(series.V) < 2 {
		return 0, 0
	}
	var positiveDelta, validSeconds float64
	for i := 1; i < len(series.V); i++ {
		deltaSeconds := 0.0
		if i < len(series.T) && i-1 < len(series.T) {
			deltaSeconds = (series.T[i] - series.T[i-1]) / 1000
		}
		if deltaSeconds <= 0 {
			continue
		}
		validSeconds += deltaSeconds
		if delta := series.V[i] - series.V[i-1]; delta > 0 {
			positiveDelta += delta
		}
	}
	rate := 0.0
	if validSeconds > 0 {
		rate = positiveDelta / validSeconds
	}
	return int64(math.Round(positiveDelta)), rate
}
