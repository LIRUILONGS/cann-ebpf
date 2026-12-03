package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cann-ebpf/internal/diagnose"
	"cann-ebpf/internal/report"
)

// cmdReport renders a standalone, offline performance dashboard from an
// existing run. It is strictly read-only: it never attaches probes and never
// rewrites spans.jsonl/device.jsonl.
func cmdReport(args []string) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	input := fs.String("input", "", "run directory or spans.jsonl path")
	metricsPath := fs.String("metrics", "", "metrics.jsonl path or metrics run directory (optional)")
	stacksPath := fs.String("stacks", "", "stacks run directory or stacks.folded path (optional)")
	outPath := fs.String("out", "report.html", "write the standalone HTML report to this file")
	title := fs.String("title", "", "report title")
	minDuration := fs.Duration("min-duration", 50*time.Microsecond, "minimum span duration shown on the timeline")
	slowThreshold := fs.Duration("slow-threshold", time.Millisecond, "slow span threshold used by the CDF, heatmap and evidence counters")
	topN := fs.Int("top", report.DefaultTopN, "maximum number of functions in the TopN chart")
	maxLanes := fs.Int("max-lanes", 64, "maximum number of TID lanes embedded in the timeline")
	maxSpans := fs.Int("max-spans", attachReportDefaultMaxSpans, "maximum scatter points embedded in the HTML; 0 keeps all spans")
	bucketCount := fs.Int("buckets", 160, "number of time buckets used by the heatmap and device busy chart")
	deviceMode := fs.String("device-mode", "matched", "device embedding: matched or none")
	deviceContainerID := fs.String("device-container-id", "", "container id used to translate device pid/tid when pidmap.json is absent")
	// 1024, not 256: a real --memory --network --npu-smi-ext capture produced
	// 604 eligible series. Truncating at 256 dropped 348 of them, and because the
	// memnet/net chart families are projected from these series, three charts
	// vanished entirely (memcpy size mix, IOVA alloc size, TCP size) with no
	// visible error beyond a warning line. Memory is not the constraint here:
	// embedding all 604 added ~280 KB to a 1.5 MB report.
	maxSeries := fs.Int("max-series", 1024, "maximum number of metric series embedded in the report")
	groupsFlag := fs.String("groups", "", "only export these categories, comma separated (see --list-groups)")
	listGroupsFlag := fs.Bool("list-groups", false, "print the export categories and exit")
	splitDir := fs.String("split", "", "write one file per category into this directory, plus index.html")
	formatFlag := fs.String("format", "html", "report output formats: html, md, pdf or a combination")
	imagesFlag := fs.Bool("images", false, "also render a PNG of each exported document (needs a browser; used by the Markdown export)")
	browserFlag := fs.String("browser", "", "browser executable for --images (default: auto-detect Chrome/Chromium/Edge)")
	groupsFormat := fs.String("groups-format", "md", "format of --list-groups output: md, json or csv")
	groupsOut := fs.String("groups-out", "", "write the --list-groups output to this file instead of stdout")
	sweepPath := fs.String("sweep", "", "sweep.json manifest for the load-latency view (optional)")
	opsPath := fs.String("ops", "", "ops.jsonl with per-op FLOPs/bytes evidence for Roofline (optional)")
	msprofTrace := fs.String("msprof-trace", "", "msprof Chrome-trace JSON (mindstudio_profiler_output/msprof_*.json or its parent dir) to add op-level charts")
	msprofTokens := fs.Int64("msprof-tokens", 0, "generated tokens covered by --msprof-trace; enables per-token columns")
	msprofDurUnit := fs.String("msprof-dur-unit", "us", "unit of the trace dur field: ns, us or ms (msprof task durations are us)")
	eventsPath := fs.String("events", "", "events.jsonl with deployment/change annotations (optional)")
	offCPUPath := fs.String("offcpu", "", "offcpu.jsonl with exact off-CPU intervals (optional)")
	otelPath := fs.String("otel", "", "otel.jsonl with cross-service trace spans (optional)")
	abAPath := fs.String("ab-a", "", "run directory for A/B side A (optional)")
	abBPath := fs.String("ab-b", "", "run directory for A/B side B (optional)")
	abWorkloadID := fs.String("ab-workload-id", "", "fixed workload id shared by A/B runs")
	rooflinePeakTFLOPS := fs.Float64("roofline-peak-tflops", 0, "verified reference peak TFLOPS for Roofline")
	rooflinePeakGBPS := fs.Float64("roofline-peak-gbps", 0, "verified reference peak GB/s for Roofline")
	rooflineDType := fs.String("roofline-dtype", "", "dtype associated with the Roofline peak values")
	topologyRootService := fs.String("topology-root-service", "", "optional observed root service for topology")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// --list-groups documents the taxonomy and needs no input at all.
	if *listGroupsFlag {
		list, err := report.RenderGroupsList(*groupsFormat)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: %v\n", err)
			return 2
		}
		if strings.TrimSpace(*groupsOut) == "" {
			os.Stdout.Write(list)
			return 0
		}
		if strings.EqualFold(strings.TrimSpace(*groupsFormat), "csv") {
			list = withCSVBOM(list)
		}
		if err := os.WriteFile(*groupsOut, list, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "report: write %s: %v\n", *groupsOut, err)
			return 4
		}
		fmt.Printf("report groups out=%s format=%s bytes=%d\n", *groupsOut, *groupsFormat, len(list))
		return 0
	}
	if strings.TrimSpace(*input) == "" && strings.TrimSpace(*metricsPath) == "" && strings.TrimSpace(*stacksPath) == "" {
		fmt.Fprintln(os.Stderr, "report: --input, --metrics, and/or --stacks is required")
		return 2
	}
	if strings.TrimSpace(*outPath) == "" {
		fmt.Fprintln(os.Stderr, "report: --out must not be empty")
		return 2
	}
	groups, groupsErr := report.ParseGroups(*groupsFlag)
	if groupsErr != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", groupsErr)
		return 2
	}
	formats, formatErr := parseFormats(*formatFlag)
	if formatErr != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", formatErr)
		return 2
	}
	if *minDuration < 0 || *slowThreshold < 0 || *topN <= 0 || *maxLanes <= 0 || *maxSpans < 0 || *bucketCount <= 0 || *maxSeries <= 0 {
		fmt.Fprintln(os.Stderr, "report: durations must be non-negative and counts must be positive")
		return 2
	}
	if *rooflinePeakTFLOPS < 0 || *rooflinePeakGBPS < 0 {
		fmt.Fprintln(os.Stderr, "report: roofline peak values must be non-negative")
		return 2
	}
	if (strings.TrimSpace(*abAPath) == "") != (strings.TrimSpace(*abBPath) == "") {
		fmt.Fprintln(os.Stderr, "report: --ab-a and --ab-b must be provided together")
		return 2
	}
	mode := strings.ToLower(strings.TrimSpace(*deviceMode))
	if mode != "matched" && mode != "none" {
		fmt.Fprintln(os.Stderr, "report: --device-mode must be matched or none")
		return 2
	}
	var in *diagnose.Input
	var err error
	if strings.TrimSpace(*input) != "" {
		in, err = diagnose.Load(*input)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: %v\n", err)
			return 4
		}
	}
	path := strings.TrimSpace(*metricsPath)
	if path == "" && strings.TrimSpace(*input) != "" {
		candidate := *input
		if info, statErr := os.Stat(candidate); statErr == nil && info.IsDir() {
			candidate = filepath.Join(candidate, "metrics.jsonl")
		} else {
			candidate = filepath.Join(filepath.Dir(candidate), "metrics.jsonl")
		}
		if _, statErr := os.Stat(candidate); statErr == nil {
			path = candidate
		}
	}
	if info, statErr := os.Stat(path); statErr == nil && info.IsDir() {
		path = filepath.Join(path, "metrics.jsonl")
	}
	var metricsData *report.MetricsData
	if path != "" {
		metricsData, err = report.LoadMetrics(path, report.MetricsOptions{MaxSeries: *maxSeries})
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: metrics: %v\n", err)
			return 4
		}
	}
	options := report.Options{
		Title:               *title,
		StacksPath:          *stacksPath,
		MinDurationNS:       int64(*minDuration),
		SlowThresholdNS:     int64(*slowThreshold),
		BucketCount:         *bucketCount,
		TopN:                *topN,
		MaxLanes:            *maxLanes,
		MaxSpanPoints:       *maxSpans,
		DeviceMode:          mode,
		DeviceContainerID:   *deviceContainerID,
		SweepPath:           *sweepPath,
		OpsPath:             *opsPath,
		MSPROFTracePath:     *msprofTrace,
		MSPROFTokens:        *msprofTokens,
		MSPROFDurUnit:       *msprofDurUnit,
		EventsPath:          *eventsPath,
		OffCPUPath:          *offCPUPath,
		OTelPath:            *otelPath,
		ABAPath:             *abAPath,
		ABBRunPath:          *abBPath,
		ABWorkloadID:        *abWorkloadID,
		RooflinePeakTFLOPS:  *rooflinePeakTFLOPS,
		RooflinePeakGBPS:    *rooflinePeakGBPS,
		RooflineDType:       *rooflineDType,
		TopologyRootService: *topologyRootService,
	}
	var data report.Data
	if in == nil && metricsData == nil && strings.TrimSpace(*stacksPath) != "" {
		data, err = report.Build(nil, options)
	} else {
		data, err = report.BuildWithMetrics(in, metricsData, options)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "report: %v\n", err)
		return 3
	}
	if strings.TrimSpace(*stacksPath) != "" && data.Flamegraph == nil {
		flamegraph, flamegraphErr := report.LoadFlamegraph(*stacksPath)
		if flamegraphErr != nil {
			fmt.Fprintf(os.Stderr, "report: stacks: %v\n", flamegraphErr)
			return 4
		}
		data.Flamegraph = flamegraph
	}
	expOpts := exportOptions{formats: formats, images: *imagesFlag, browser: *browserFlag}
	if strings.TrimSpace(*splitDir) != "" {
		return writeGroupSplit(*splitDir, data, expOpts)
	}
	report.FilterByGroups(&data, groups)
	outDir := filepath.Dir(*outPath)
	stem := strings.TrimSuffix(filepath.Base(*outPath), filepath.Ext(*outPath))
	if stem == "" {
		stem = "report"
	}
	written, writeFailed := writeOneDocument(outDir, stem, data, expOpts)
	if len(written) == 0 {
		return 4
	}
	if writeFailed {
		return 4
	}
	deviceIntervals := 0
	if data.Device != nil {
		deviceIntervals = len(data.Device.Intervals)
	}
	metricSeries := 0
	if data.Metrics != nil {
		metricSeries = len(data.Metrics.Series)
	}
	flamegraphState := "none"
	if data.Flamegraph != nil {
		flamegraphState = "unavailable"
		if data.Flamegraph.Status.Available {
			flamegraphState = "available"
		}
	}
	groupNote := ""
	spansShown := data.Summary.Spans
	if len(groups) > 0 {
		groupNote = " groups=" + strings.Join(groups, ",")
		spansShown = len(data.Spans)
	}
	var totalBytes int64
	for _, f := range written {
		if st, err := os.Stat(f); err == nil {
			totalBytes += st.Size()
		}
	}
	fmt.Printf("report out=%s%s formats=%s spans=%d device_intervals=%d metrics_series=%d flamegraph=%s bytes=%d\n",
		*outPath, groupNote, strings.Join(formats, ","), spansShown,
		deviceIntervals, metricSeries, flamegraphState, totalBytes)
	return 0
}
