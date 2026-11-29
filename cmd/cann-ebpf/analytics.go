package main

import (
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"cann-ebpf/internal/analytics"
	"cann-ebpf/internal/metrics"
)

// cmdAnalytics aggregates a run's metrics.jsonl into windowed statistics and
// writes them as CSV or JSON.
//
// This is the replacement for "point the report at raw samples": a gauge gets
// exact p50/p95/p99 per window, a counter gets a per-second rate instead of a
// rising total, and the result is a flat table any SQL tool can read.
func cmdAnalytics(args []string) int {
	fs := flag.NewFlagSet("analytics", flag.ContinueOnError)
	input := fs.String("input", "", "metrics.jsonl path or a run directory containing it")
	out := fs.String("out", "", "output file (empty = stdout)")
	format := fs.String("format", "csv", "output format: csv or json")
	window := fs.Duration("window", time.Minute, "aggregation window")
	percentiles := fs.String("percentiles", "50,95,99", "comma separated percentiles on a 0-100 scale, e.g. 50,95,99,99.9")
	metricPattern := fs.String("metric", "", "metric name glob, e.g. 'npu_hccs_*' (empty = all)")
	source := fs.String("source", "", "only this source")
	device := fs.String("device", "", "only this device")
	groupBy := fs.String("group-by", "", "extra dimensions to split by, e.g. 'lane,handler'")
	labelFilters := fs.String("label", "", "label filters as k=v,k2=v2")
	verdictsOnly := fs.Bool("verdicts", false, "emit structured verdicts (conclusions with evidence) instead of rows")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*input) == "" {
		fmt.Fprintln(os.Stderr, "analytics: --input is required")
		return 2
	}
	if *window <= 0 {
		fmt.Fprintln(os.Stderr, "analytics: --window must be positive")
		return 2
	}

	path := *input
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, "metrics.jsonl")
	}

	points, err := metrics.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "analytics: read metrics: %v\n", err)
		return 3
	}
	if len(points) == 0 {
		fmt.Fprintf(os.Stderr, "analytics: %s contains no points\n", path)
		return 3
	}

	parsedPercentiles, err := parsePercentiles(*percentiles)
	if err != nil {
		fmt.Fprintf(os.Stderr, "analytics: %v\n", err)
		return 2
	}
	labels, err := parseLabelFilter(*labelFilters)
	if err != nil {
		fmt.Fprintf(os.Stderr, "analytics: %v\n", err)
		return 2
	}

	opts := analytics.Options{
		Window:        *window,
		Percentiles:   parsedPercentiles,
		MetricInclude: *metricPattern,
		Source:        *source,
		Device:        *device,
		Labels:        labels,
		GroupBy:       splitList(*groupBy),
	}
	rows, err := analytics.Aggregate(points, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "analytics: %v\n", err)
		return 4
	}
	if len(rows) == 0 && !*verdictsOnly {
		fmt.Fprintln(os.Stderr, "analytics: no rows matched the filters")
		return 5
	}

	var payload []byte
	if *verdictsOnly {
		verdicts := analytics.Evaluate(rows)
		if verdicts == nil {
			// Marshal an empty array rather than null: null is not valid JSON
			// for a list consumer and reads like "the check did not run".
			verdicts = []analytics.Verdict{}
		}
		doc := analytics.NewDocument(*window, metrics.PlatformLabels("", ""), nil, verdicts)
		payload, err = json.MarshalIndent(doc, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "analytics: render verdicts: %v\n", err)
			return 4
		}
		payload = append(payload, '\n')
		if *out == "" {
			_, _ = os.Stdout.Write(payload)
		} else if writeErr := os.WriteFile(*out, payload, 0o644); writeErr != nil {
			fmt.Fprintf(os.Stderr, "analytics: write %s: %v\n", *out, writeErr)
			return 6
		}
		if *out == "" {
			fmt.Fprintf(os.Stderr, "analytics verdicts=%d rows=%d window=%s\n", len(verdicts), len(rows), *window)
		} else {
			fmt.Printf("analytics verdicts=%d rows=%d window=%s\n", len(verdicts), len(rows), *window)
		}
		return 0
	}
	switch strings.ToLower(*format) {
	case "csv":
		payload, err = renderAnalyticsCSV(rows, parsedPercentiles)
	case "json":
		// Emit the versioned observation document, not a bare row array: the
		// platform fingerprint and the verdicts belong with the numbers.
		doc := analytics.NewDocument(*window, metrics.PlatformLabels("", ""), rows, analytics.Evaluate(rows))
		if validErr := doc.Validate(); validErr != nil {
			fmt.Fprintf(os.Stderr, "analytics: %v\n", validErr)
			return 4
		}
		payload, err = json.MarshalIndent(doc, "", "  ")
		if err == nil {
			payload = append(payload, '\n')
		}
	default:
		fmt.Fprintf(os.Stderr, "analytics: unknown --format %q\n", *format)
		return 2
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "analytics: render: %v\n", err)
		return 4
	}

	if *out == "" {
		if _, err := os.Stdout.Write(payload); err != nil {
			fmt.Fprintf(os.Stderr, "analytics: write stdout: %v\n", err)
			return 6
		}
	} else if err := os.WriteFile(*out, payload, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "analytics: write %s: %v\n", *out, err)
		return 6
	}

	counters, gauges, histograms := 0, 0, 0
	for _, row := range rows {
		switch row.Kind {
		case string(metrics.KindCounter):
			counters++
		case string(metrics.KindHistogram):
			histograms++
		default:
			gauges++
		}
	}
	// Keep stdout pure when it carries the payload.
	summaryWriter := os.Stdout
	if *out == "" {
		summaryWriter = os.Stderr
	}
	fmt.Fprintf(summaryWriter, "analytics rows=%d gauges=%d counters=%d histograms=%d window=%s source=%s\n",
		len(rows), gauges, counters, histograms, *window, path)
	return 0
}

// summarize writes the human summary to stderr when stdout carries data, so a
// piped consumer (jq, python json) never has to strip a trailing status line.
func summarize(outPath, format string, n int) {
	writer := os.Stdout
	if outPath == "" {
		writer = os.Stderr
	}
	fmt.Fprintf(writer, "analytics %s rows=%d bytes=%d\n", format, n, n)
}

func renderAnalyticsCSV(rows []analytics.Row, percentiles []float64) ([]byte, error) {
	keys := make([]string, 0, len(percentiles))
	for _, p := range percentiles {
		keys = append(keys, fmt.Sprintf("p%g", p*100))
	}
	// Union of group label names, so the CSV header is stable regardless of row order.
	groupKeys := map[string]struct{}{}
	for _, row := range rows {
		for key := range row.Group {
			groupKeys[key] = struct{}{}
		}
	}
	groups := make([]string, 0, len(groupKeys))
	for key := range groupKeys {
		groups = append(groups, key)
	}
	sort.Strings(groups)

	var builder strings.Builder
	writer := csv.NewWriter(&builder)
	header := []string{"window_start", "window_end", "metric", "source", "device", "kind", "unit", "count", "min", "max", "mean"}
	header = append(header, keys...)
	header = append(header, "delta", "rate_per_sec", "resets")
	header = append(header, groups...)
	if err := writer.Write(header); err != nil {
		return nil, err
	}

	for _, row := range rows {
		startNS, endNS := row.WindowStartNS, row.WindowEndNS
		if row.WindowStartWallNS > 0 {
			// Prefer the wall clock so the CSV is joinable with logs.
			shift := row.WindowStartWallNS - row.WindowStartNS
			startNS, endNS = row.WindowStartWallNS, row.WindowEndNS+shift
		}
		record := []string{
			time.Unix(0, startNS).UTC().Format(time.RFC3339Nano),
			time.Unix(0, endNS).UTC().Format(time.RFC3339Nano),
			row.Metric, row.Source, row.Device, row.Kind, row.Unit,
			strconv.Itoa(row.Count),
			formatFloat(row.Min), formatFloat(row.Max), formatFloat(row.Mean),
		}
		for _, key := range keys {
			record = append(record, formatFloat(row.Percentiles[key]))
		}
		record = append(record, formatFloat(row.Delta), formatFloat(row.RateSec), strconv.Itoa(row.Resets))
		for _, key := range groups {
			record = append(record, row.Group[key])
		}
		if err := writer.Write(record); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return []byte(builder.String()), nil
}

// formatFloat keeps full precision but never emits NaN/Inf, which CSV readers
// interpret inconsistently.
func formatFloat(value float64) string {
	if value != value { // NaN
		return ""
	}
	if value > 1e308 || value < -1e308 {
		return ""
	}
	return strconv.FormatFloat(value, 'g', -1, 64)
}

func parsePercentiles(raw string) ([]float64, error) {
	fields := splitList(raw)
	if len(fields) == 0 {
		return nil, nil
	}
	out := make([]float64, 0, len(fields))
	for _, field := range fields {
		value, err := strconv.ParseFloat(field, 64)
		if err != nil {
			return nil, fmt.Errorf("--percentiles: %q is not a number", field)
		}
		if value <= 0 || value >= 100 {
			return nil, fmt.Errorf("--percentiles: %q must be between 0 and 100 exclusive", field)
		}
		out = append(out, value/100)
	}
	return out, nil
}

func parseLabelFilter(raw string) (map[string]string, error) {
	fields := splitList(raw)
	if len(fields) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(fields))
	for _, field := range fields {
		parts := strings.SplitN(field, "=", 2)
		if len(parts) != 2 || parts[0] == "" {
			return nil, fmt.Errorf("--label: %q must be key=value", field)
		}
		out[parts[0]] = parts[1]
	}
	return out, nil
}

func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
