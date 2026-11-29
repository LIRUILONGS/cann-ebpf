package export

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"cann-ebpf/internal/metrics"
)

// RenderMetrics turns cann.metrics.v1 points into Prometheus text exposition.
//
// The existing Render() only covers the host-span diagnosis report, so device
// metrics (DCMI, HCCS, msprof AI Core, driver counters) never reached
// Prometheus. This closes that gap and is what a Grafana dashboard scrapes.
//
// Naming rules:
//   - gauge/counter names are exported as-is (they are already npu_*)
//   - histograms become name_bucket / name_sum / name_count
//   - counters keep _total, so PromQL rate() works
func RenderMetrics(points []metrics.Point) string {
	var builder strings.Builder
	seen := map[string]string{} // metric name -> prometheus type already declared

	// Two reductions, both required for a usable scrape:
	//   1. collapse history to the newest sample per series (a scrape is a
	//      point-in-time snapshot, not a replay);
	//   2. drop forensic labels (tid/fd/cgroup) and aggregate, because they
	//      multiply the series count by orders of magnitude.
	points = boundCardinality(points)
	if len(points) > maxExportedSeries {
		points = points[:maxExportedSeries]
	}

	// Deterministic order keeps diffs and scrapes stable.
	sorted := append([]metrics.Point(nil), points...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Name != sorted[j].Name {
			return sorted[i].Name < sorted[j].Name
		}
		return labelString(sorted[i].Labels) < labelString(sorted[j].Labels)
	})

	for _, point := range sorted {
		name := sanitizeMetricName(point.Name)
		if name == "" {
			continue
		}
		// Device and source are first-class fields on the point, not labels.
		// Without folding them back in, all cards collapse into one series.
		labels := pointLabels(point)
		switch point.Kind {
		case metrics.KindHistogram:
			if point.Histogram == nil {
				continue
			}
			if _, ok := seen[name]; !ok {
				fmt.Fprintf(&builder, "# HELP %s %s\n# TYPE %s histogram\n", name,
					escapeHelp(helpFor(name)), name)
				seen[name] = "histogram"
			}
			labelText := labelString(labels)
			cumulative := int64(0)
			for i, bound := range point.Histogram.Buckets {
				if i >= len(point.Histogram.Counts) {
					break
				}
				if point.Histogram.Cumulative {
					cumulative = point.Histogram.Counts[i]
				} else {
					cumulative += point.Histogram.Counts[i]
				}
				fmt.Fprintf(&builder, "%s_bucket%s %d\n", name,
					labelStringWith(labels, "le", formatBound(bound)), cumulative)
			}
			fmt.Fprintf(&builder, "%s_bucket%s %d\n", name,
				labelStringWith(labels, "le", "+Inf"), point.Histogram.Count)
			fmt.Fprintf(&builder, "%s_sum%s %s\n", name, labelText, formatValue(point.Histogram.Sum))
			fmt.Fprintf(&builder, "%s_count%s %d\n", name, labelText, point.Histogram.Count)
		case metrics.KindCounter:
			if point.Value == nil {
				continue
			}
			if _, ok := seen[name]; !ok {
				fmt.Fprintf(&builder, "# HELP %s %s\n# TYPE %s counter\n", name,
					escapeHelp(helpFor(name)), name)
				seen[name] = "counter"
			}
			fmt.Fprintf(&builder, "%s%s %s\n", name, labelString(labels), formatValue(*point.Value))
		default:
			if point.Value == nil {
				continue
			}
			if _, ok := seen[name]; !ok {
				fmt.Fprintf(&builder, "# HELP %s %s\n# TYPE %s gauge\n", name,
					escapeHelp(helpFor(name)), name)
				seen[name] = "gauge"
			}
			fmt.Fprintf(&builder, "%s%s %s\n", name, labelString(labels), formatValue(*point.Value))
		}
	}
	return builder.String()
}

func helpFor(name string) string {
	switch {
	case strings.HasPrefix(name, "npu_ai_core_"):
		return "AI Core pipe utilisation from msprof system profiling (device-wide)."
	case strings.HasPrefix(name, "npu_ai_vector_core_"):
		return "AI Vector Core pipe utilisation from msprof system profiling (device-wide)."
	case strings.HasPrefix(name, "npu_hccs_"):
		return "HCCS passive lane counters from npu-smi."
	case strings.HasPrefix(name, "npu_platform_"):
		return "Platform identity: driver, firmware, kernel and architecture."
	case strings.HasPrefix(name, "npu_driver_"):
		return "Driver-layer kprobe metrics collected by eBPF."
	default:
		return "Ascend NPU metric collected by cann-ebpf."
	}
}

func escapeHelp(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\\", "\\\\"), "\n", " ")
}

// sanitizeMetricName keeps only [a-zA-Z0-9_:]; an invalid name is dropped rather
// than silently renamed, because a wrong name breaks every downstream query.
func sanitizeMetricName(name string) string {
	if name == "" {
		return ""
	}
	var builder strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == ':':
			builder.WriteRune(r)
		default:
			return ""
		}
	}
	return builder.String()
}

func labelString(labels map[string]string) string {
	return labelStringWith(labels, "", "")
}

// labelStringWith renders {k="v",...} with an optional extra pair.
func labelStringWith(labels map[string]string, extraKey, extraValue string) string {
	if len(labels) == 0 && extraKey == "" {
		return ""
	}
	keys := make([]string, 0, len(labels)+1)
	for key := range labels {
		keys = append(keys, key)
	}
	if extraKey != "" {
		keys = append(keys, extraKey)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := labels[key]
		if key == extraKey {
			value = extraValue
		}
		// %q already applies Prometheus-compatible escaping (\" and \\\\).
		parts = append(parts, fmt.Sprintf("%s=%q", key, value))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func formatValue(value float64) string {
	// Prometheus text format accepts exponents; %g keeps it compact.
	return strings.TrimSpace(fmt.Sprintf("%g", value))
}

func formatBound(value float64) string {
	return formatValue(value)
}

// MetricsForRun appends the run's device metrics in Prometheus form. It is a
// no-op when the run has no metrics.jsonl, so span-only runs keep working.
func MetricsForRun(runDir string) (string, bool) {
	path := filepath.Join(runDir, "metrics.jsonl")
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		return "", false
	}
	points, err := metrics.ReadFile(path)
	if err != nil || len(points) == 0 {
		return "", false
	}
	return RenderMetrics(points), true
}

// BuildAll renders everything a run has: span-based diagnosis when spans.jsonl
// is present, plus device metrics when metrics.jsonl is present. A metrics-only
// run (no attach) must still export, and a span-only run must not be broken by a
// missing metrics file, so either half may be absent.
func BuildAll(input string) (string, string, error) {
	run, err := resolveRun(input)
	if err != nil {
		return "", "", err
	}
	var text string
	spanText, _, spanErr := Build(run)
	if spanErr == nil {
		text += spanText
	}
	if extra, ok := MetricsForRun(run); ok {
		text += extra
	}
	if text == "" {
		if spanErr != nil {
			return "", run, spanErr
		}
		return "", run, fmt.Errorf("run %s has neither spans.jsonl nor metrics.jsonl", run)
	}
	return text, run, nil
}

// resolveRun accepts a run directory that only has metrics.jsonl. LatestRun
// deliberately requires spans.jsonl, but a metrics-only sample run is still a
// valid export target; without this fallback `cann-ebpf metrics` refuses to
// export device metrics that were just collected.
func resolveRun(input string) (string, error) {
	info, err := os.Stat(input)
	if err == nil {
		if info.IsDir() {
			if _, statErr := os.Stat(filepath.Join(input, "metrics.jsonl")); statErr == nil {
				if _, spanErr := os.Stat(filepath.Join(input, "spans.jsonl")); spanErr != nil {
					return input, nil
				}
			}
		} else if filepath.Base(input) == "metrics.jsonl" {
			return filepath.Dir(input), nil
		}
	}
	return LatestRun(input)
}

// pointLabels merges the device and source fields into the label set so a
// per-card metric stays per-card in Prometheus.
func pointLabels(point metrics.Point) map[string]string {
	labels := make(map[string]string, len(point.Labels)+2)
	for key, value := range point.Labels {
		labels[key] = value
	}
	if point.Device != "" {
		if _, exists := labels["device"]; !exists {
			labels["device"] = point.Device
		}
	}
	if point.Source != "" {
		if _, exists := labels["source"]; !exists {
			labels["source"] = point.Source
		}
	}
	return labels
}

// latestPerSeries collapses the history to one point per series, keeping the
// greatest MonoNS. Ties keep the later input, which matches file order.
func latestPerSeries(points []metrics.Point) []metrics.Point {
	type entry struct {
		point  metrics.Point
		latest int64
	}
	seen := make(map[string]entry, len(points))
	for _, point := range points {
		key := point.Name + "\x00" + point.Device + "\x00" + point.Source + "\x00" + labelString(pointLabels(point))
		existing, ok := seen[key]
		if !ok || point.MonoNS >= existing.latest {
			seen[key] = entry{point: point, latest: point.MonoNS}
		}
	}
	out := make([]metrics.Point, 0, len(seen))
	for _, item := range seen {
		out = append(out, item.point)
	}
	return out
}
