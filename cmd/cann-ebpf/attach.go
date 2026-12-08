package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cann-ebpf/internal/discovery"
	"cann-ebpf/internal/probes"
)

// cmdAttach is the eBPF entry point. With --pid auto (the default) it uses the
// same read-only discovery rules as discover; an explicit comma-separated
// PID list remains available for narrow debugging runs.
func cmdAttach(args []string) int {
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	pidList := fs.String("pid", "", "comma-separated target PIDs, or 'auto' (default: auto)")
	all := fs.Bool("all", false, "attach every process matched by the profile")
	profileName := fs.String("profile", "vllm-ascend", "profile name or path")
	profilesDir := fs.String("profiles-dir", "profiles", "profiles directory")
	procRoot := fs.String("proc-root", "/proc", "procfs root for discovery")
	duration := fs.Duration("duration", 10*time.Second, "capture duration")
	outputDir := fs.String("output", "", "output directory")
	minDuration := fs.Duration("min-duration", 0, "minimum span duration")
	contextSocket := fs.String("context-socket", "", "override Unix socket for vLLM batch/request context")
	noContext := fs.Bool("no-context", false, "disable contextfeed/plugin socket; use pure-eBPF spans only")
	pythonBatch := fs.Bool("python-batch", false, "enable read-only pure-eBPF vLLM SchedulerOutput batch probe")
	pythonBatchLib := fs.String("python-batch-lib", "", "explicit libpython3.12.so path for --python-batch")
	pythonBatchOffsets := fs.String("python-batch-offsets", "", "CPython/vLLM offset bundle JSON (default: embedded pinned profile)")
	pythonBatchMaxEvents := fs.Int("python-batch-max-events", 20000, "maximum batch ring-buffer events retained per worker")
	pythonBatchRequireType := fs.String("python-batch-require-type", "SchedulerOutput", "required batch owner type substring")
	blockingMode := fs.String("blocking", "auto", "host blocking probes: auto|on|off (sched_switch off-CPU and futex_wait)")
	hardwareMode := fs.String("hardware", "auto", "coarse hardware sampling: auto|on|off")
	hardwareInterval := fs.Duration("hardware-interval", 0, "hardware sampling interval override (default: profile hardware.interval_s)")
	hardwareBackend := fs.String("hardware-backend", "", "hardware backend: npu-smi (default) or dcmi (requires dcmi_probe)")
	metricsMode := fs.String("metrics", "auto", "integrated cann.metrics.v1 sampling: auto|on|off")
	metricsNPUBackend := fs.String("metrics-npu-backend", "auto", "NPU metrics backend: auto|dcmi|npu-smi|both|off")
	metricsInterval := fs.Duration("metrics-interval", time.Second, "base interval for DCMI, process, cgroup, system and Prometheus metrics")
	metricsDriver := fs.Bool("metrics-driver", false, "also collect NPU driver-layer eBPF metrics (kprobes + ioctl tracepoints)")
	metricsMemory := fs.Bool("metrics-memory", false, "also collect memory/IOMMU eBPF metrics (memcpy size mix, IOVA paths, rcache hit rate, allocation mode)")
	metricsNetwork := fs.Bool("metrics-network", false, "also collect network eBPF metrics (tcp send/recv, retransmit, loss, dev_queue_xmit)")
	metricsProc := fs.Bool("metrics-proc", false, "also sample CPU/RSS for the discovered target PIDs")
	metricsSystem := fs.Bool("metrics-system", false, "also sample host CPU/load/memory/PSI/disk/net/thermal/frequency metrics")
	metricsDCMIExt := fs.Bool("metrics-dcmi-ext", false, "sample extended DCMI scalar metrics (AIVector/AICPU/CtrlCPU/NPU, clocks, HBM bandwidth/temperature, ECC, voltage, PCIe, health errors)")
	metricsDCMIExtInterval := fs.Duration("metrics-dcmi-ext-interval", 10*time.Second, "DCMI extended sampling interval (minimum 5s)")
	metricsHCCS := fs.Bool("metrics-hccs", false, "sample passive HCCS lane counters via npu-smi info -t hccs -i N -c 0")
	metricsHCCSInterval := fs.Duration("metrics-hccs-interval", 30*time.Second, "HCCS passive sampling interval (minimum 10s; 10s is diagnostic only)")
	var metricsCgroups repeatStrings
	fs.Var(&metricsCgroups, "metrics-cgroup", "cgroup v2 path to sample (repeatable)")
	var prometheusTargets repeatStrings
	fs.Var(&prometheusTargets, "prometheus", "Prometheus endpoint as [name=]http(s)://host/metrics (repeatable)")
	var prometheusInclude repeatStrings
	fs.Var(&prometheusInclude, "prometheus-include", "Prometheus metric-name allowlist regex (repeatable)")
	deviceJSONL := fs.String("device-jsonl", "", "external msPTI collector device.jsonl to import into the run directory")
	preflightMode := fs.String("preflight", "enforce", "environment preflight before attach: enforce|warn|off")
	reportFlag := fs.String("report", "off", "generate HTML after capture: off|auto|<path>")
	profileJSON := fs.String("profile-json", "auto", "write a read-only profile.json beside the evidence: auto|off")
	reportTitle := fs.String("report-title", "", "auto report title override")
	reportMaxSpans := fs.Int("report-max-spans", attachReportDefaultMaxSpans, "maximum scatter points embedded in the auto report; 0 keeps all")
	jsonOut := fs.Bool("json", false, "json summary")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *reportMaxSpans < 0 {
		fmt.Fprintln(os.Stderr, "attach: --report-max-spans must be >= 0")
		return 2
	}
	if *metricsInterval <= 0 {
		fmt.Fprintln(os.Stderr, "attach: --metrics-interval must be > 0")
		return 2
	}
	if *metricsDCMIExtInterval <= 0 {
		fmt.Fprintln(os.Stderr, "attach: --metrics-dcmi-ext-interval must be > 0")
		return 2
	}
	if *metricsHCCSInterval <= 0 {
		fmt.Fprintln(os.Stderr, "attach: --metrics-hccs-interval must be > 0")
		return 2
	}
	if code := runPreflightGate(*preflightMode); code != 0 {
		return code
	}

	profile, _, err := discovery.LoadProfileByName(*profilesDir, *profileName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "attach: load profile: %v\n", err)
		return 2
	}

	selection := strings.TrimSpace(*pidList)
	autoSelect := *all || selection == "" || strings.EqualFold(selection, "auto")
	var pids []int
	if autoSelect {
		procs, scanErr := discovery.FindProcesses(*procRoot)
		if scanErr != nil {
			fmt.Fprintf(os.Stderr, "attach: discover %s: %v\n", *procRoot, scanErr)
			return 4
		}
		targets, selectErr := chooseTargets(procs, []*discovery.LoadedProfile{profile}, 0, 0)
		if selectErr != nil {
			fmt.Fprintf(os.Stderr, "attach: automatic discovery: %v\n", selectErr)
			return 3
		}
		for _, target := range targets {
			pids = append(pids, target.Process.PID)
		}
		if len(pids) == 0 {
			fmt.Fprintln(os.Stderr, "attach: automatic discovery found no target")
			return 3
		}
	} else {
		pids, err = parsePIDList(selection)
		if err != nil || len(pids) == 0 {
			fmt.Fprintf(os.Stderr, "attach: invalid --pid %q\n", selection)
			return 2
		}
		for _, pid := range pids {
			proc, readErr := discovery.ReadProcess(*procRoot, pid)
			if readErr != nil {
				fmt.Fprintf(os.Stderr, "attach: pid %d: %v\n", pid, readErr)
				return 4
			}
			match := discovery.EvaluateMatch(profile.Doc.Spec.Match, proc)
			if !match.Matched || match.Excluded {
				fmt.Fprintf(os.Stderr, "attach: pid %d does not match profile %s\n", pid, profile.Name)
				return 3
			}
		}
	}

	contextSocketPath := strings.TrimSpace(*contextSocket)
	if *noContext {
		contextSocketPath = ""
	} else if contextSocketPath == "" && profile.Doc.Spec.Context.Plugin != nil {
		contextSocketPath = profile.Doc.Spec.Context.Plugin.Socket
	}
	if *outputDir == "" {
		*outputDir = filepath.Join("runs", fmt.Sprintf("ebpf-%d", time.Now().Unix()))
	}
	prometheusSpecs, err := parsePrometheusSpecs(prometheusTargets)
	if err != nil {
		fmt.Fprintf(os.Stderr, "attach: %v\n", err)
		return 2
	}
	// The profile's probes.memnet / probes.network switches enable the sources
	// when the CLI flag was not given. An explicit flag wins in both directions,
	// so --metrics-memory=0 still disables a profile-enabled probe.
	explicitFlag := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicitFlag[f.Name] = true })
	memNetFromConfig, netFromConfig := false, false
	if profile != nil {
		if !explicitFlag["metrics-memory"] {
			memNetFromConfig = profile.Doc.Spec.Probes.MemNet.IsEnabled()
		}
		if !explicitFlag["metrics-network"] {
			netFromConfig = profile.Doc.Spec.Probes.Network.IsEnabled()
		}
	}
	metricSources, metricsWarnings, err := buildAttachMetricSources(attachMetricsConfig{
		Mode: *metricsMode, NPUBackend: *metricsNPUBackend, Interval: *metricsInterval,
		Driver: *metricsDriver,
		Memory: *metricsMemory, Network: *metricsNetwork,
		MemoryFromConfig: memNetFromConfig, NetworkFromConfig: netFromConfig,
		DCMIExt: *metricsDCMIExt, DCMIExtInterval: *metricsDCMIExtInterval,
		HCCS: *metricsHCCS, HCCSInterval: *metricsHCCSInterval,
		PIDs: pids, ProcRoot: *procRoot, Proc: *metricsProc,
		Cgroups: append([]string(nil), metricsCgroups...), System: *metricsSystem,
		Prometheus: prometheusSpecs, Include: append([]string(nil), prometheusInclude...),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "attach: metrics: %v\n", err)
		return 2
	}
	for _, name := range []string{"metrics.jsonl", "metrics.meta.json"} {
		path := filepath.Join(*outputDir, name)
		if _, statErr := os.Stat(path); statErr == nil {
			fmt.Fprintf(os.Stderr, "attach: refusing to reuse existing metrics evidence %s\n", path)
			return 2
		} else if !os.IsNotExist(statErr) {
			fmt.Fprintf(os.Stderr, "attach: stat %s: %v\n", path, statErr)
			return 2
		}
	}
	reportPath, err := resolveAttachReportPath(*reportFlag, *outputDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "attach: %v\n", err)
		return 2
	}
	// Capture stops at --duration, but teardown can close hundreds of uprobes
	// and collect batch summaries afterwards. Give teardown a separate grace
	// window instead of cancelling at duration+10s.
	// Ctrl-C must end the capture, not the process. Without a handler Go exits
	// immediately on SIGINT and runs no defers, so the run directory is left
	// with manifest.json at status=running, no event count, no segment hashes
	// and no summary.json — the worst possible state for an operator who
	// interrupted a long capture. Converting the signal into context
	// cancellation takes the normal early-stop path, which runs the full
	// teardown. sample/stacks/baseline already worked this way.
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithTimeout(sigCtx, *duration+2*time.Minute)
	defer cancel()
	result, err := probes.Run(probes.Options{
		Context: ctx, PIDs: pids, ProcRoot: *procRoot, Profile: profile.Doc,
		ProfileName: profile.Name, Duration: *duration, OutputDir: *outputDir,
		ToolVersion: toolVersion,
		MinDuration: *minDuration, ContextSocket: contextSocketPath,
		Blocking:         probes.BlockingMode(*blockingMode),
		HardwareMode:     *hardwareMode,
		HardwareInterval: *hardwareInterval,
		HardwareBackend:  *hardwareBackend,
		Metrics: probes.MetricsOptions{
			Enabled: len(metricSources) > 0, Interval: *metricsInterval, Sources: metricSources,
			ConfigWarnings: append([]string(nil), metricsWarnings...),
		},
		DeviceJSONL: *deviceJSONL,
		OnCaptureStart: func() {
			fmt.Fprintf(os.Stderr, "capture_start=%s\n", time.Now().UTC().Format(time.RFC3339Nano))
		},
		OnCaptureStop: func() {
			fmt.Fprintf(os.Stderr, "capture_stop=%s\n", time.Now().UTC().Format(time.RFC3339Nano))
		},
		PythonBatch: probes.PythonBatchOptions{
			Enabled:     *pythonBatch,
			LibPath:     *pythonBatchLib,
			OffsetsPath: *pythonBatchOffsets,
			MaxEvents:   *pythonBatchMaxEvents,
			RequireType: *pythonBatchRequireType,
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "attach: %v\n", err)
		return 5
	}
	fmt.Fprintf(os.Stderr, "capture_end=%s\n", time.Now().UTC().Format(time.RFC3339Nano))
	var profileSummary *attachProfileSummary
	var profileErr error
	if !strings.EqualFold(strings.TrimSpace(*profileJSON), "off") {
		profileStart := time.Now()
		profileSummary, profileErr = generateAttachProfile(*outputDir)
		if profileErr != nil {
			fmt.Fprintf(os.Stderr, "profile_json_error=%v\n", profileErr)
		}
		if profileSummary != nil {
			fmt.Fprintf(os.Stderr, "profile_json=%s bytes=%d ops=%d paths=%d completeness=%.1f%% duration=%s\n",
				profileSummary.Path, profileSummary.Bytes, profileSummary.Ops, profileSummary.Paths,
				profileSummary.Completeness*100, time.Since(profileStart).Round(time.Millisecond))
			for _, warning := range profileSummary.Warnings {
				fmt.Fprintf(os.Stderr, "profile_json_warning=%s\n", warning)
			}
		}
	}
	var reportSummary *attachReportSummary
	var reportErr error
	if reportPath != "" {
		fmt.Fprintf(os.Stderr, "report_start=%s path=%s\n", time.Now().UTC().Format(time.RFC3339Nano), reportPath)
		summary, err := generateAttachReport(*outputDir, reportPath, *reportTitle, *reportMaxSpans)
		if err != nil {
			reportErr = err
			fmt.Fprintf(os.Stderr, "report_error=%v\n", err)
		} else {
			reportSummary = &summary
			fmt.Fprintf(os.Stderr, "report_end=%s bytes=%d\n", time.Now().UTC().Format(time.RFC3339Nano), summary.Bytes)
		}
	}
	if *jsonOut {
		reportErrorText := ""
		if reportErr != nil {
			reportErrorText = reportErr.Error()
		}
		writeJSON(map[string]any{
			"backend": "ebpf", "profile": profile.Name, "pids": pids,
			"spans": len(result.Spans), "events": result.EventCount, "attachments": result.Attachments,
			"warnings": result.Warnings, "context": result.Context, "python_batch": result.PythonBatch,
			"blocking": result.Blocking, "hardware": result.Hardware, "metrics": result.Metrics,
			"metrics_config_warnings": metricsWarnings, "output": *outputDir,
			"device": result.DeviceEvidence, "profile_json": profileSummary,
			"profile_json_error": func() string {
				if profileErr != nil {
					return profileErr.Error()
				}
				return ""
			}(),
			"report": reportSummary, "report_error": reportErrorText,
		})
	} else {
		fmt.Printf("ebpf profile=%s pids=%v spans_buffered=%d events=%d output=%s\n", profile.Name, pids, len(result.Spans), result.EventCount, *outputDir)
		fmt.Printf("context batches=%d active=%d requests=%d pids=%v\n", result.Context.TotalBatches, result.Context.ActiveBatches, result.Context.RequestIDs, result.Context.PIDs)
		fmt.Printf("blocking mode=%s offcpu=%v futex=%v attached=%d failed=%d\n",
			result.Blocking.Mode, result.Blocking.OffCPU, result.Blocking.Futex, result.Blocking.Attached, result.Blocking.Failed)
		fmt.Printf("hardware source=%s available=%v samples=%d devices=%d output=%s\n",
			result.Hardware.Source, result.Hardware.Available, result.Hardware.Samples, result.Hardware.Devices, result.Hardware.Path)
		fmt.Printf("metrics enabled=%v status=%s points=%d series=%d sources=%v output=%s\n",
			result.Metrics.Enabled, result.Metrics.Status, result.Metrics.Points,
			result.Metrics.Series, result.Metrics.Sources, result.Metrics.MetricsPath)
		fmt.Printf("timings setup=%s capture=%s teardown=%s close_links=%s batch=%s consume=%s writer=%s summary=%s\n",
			result.SetupDuration.Round(time.Millisecond), result.CaptureDuration.Round(time.Millisecond),
			result.TeardownDuration.Round(time.Millisecond), result.CloseLinksDuration.Round(time.Millisecond),
			result.BatchCollectDuration.Round(time.Millisecond), result.ConsumeWaitDuration.Round(time.Millisecond),
			result.WriterCloseDuration.Round(time.Millisecond), result.SummaryDuration.Round(time.Millisecond))
		fmt.Printf("device_evidence imported=%v device=%s meta=%s pidmap=%s\n",
			result.DeviceEvidence.Imported, result.DeviceEvidence.DevicePath,
			result.DeviceEvidence.MetaPath, result.DeviceEvidence.PIDMapPath)
		if profileSummary != nil {
			fmt.Printf("profile_json path=%s bytes=%d ops=%d paths=%d completeness=%.1f%%\n",
				profileSummary.Path, profileSummary.Bytes, profileSummary.Ops,
				profileSummary.Paths, profileSummary.Completeness*100)
		}
		// Config-time warnings (a skipped optional source, for example) belong on
		// the console too, not only in the JSON payload; otherwise a capture that
		// silently lacks DCMI looks complete. Some of them already arrive through
		// result.Warnings, so print only the ones not seen yet.
		seenWarnings := make(map[string]bool, len(result.Warnings))
		for _, warning := range result.Warnings {
			seenWarnings[warning] = true
		}
		for _, warning := range metricsWarnings {
			if seenWarnings[warning] {
				continue
			}
			seenWarnings[warning] = true
			fmt.Printf("WARN %s\n", warning)
		}
		if reportSummary != nil {
			fmt.Printf("report out=%s spans=%d metrics_series=%d downsampled=%v bytes=%d status=%s\n",
				reportSummary.Path, reportSummary.Spans, reportSummary.MetricsSeries,
				reportSummary.Downsampled, reportSummary.Bytes, reportSummary.Status)
		}
		for _, batch := range result.PythonBatch {
			fmt.Printf("python_batch pid=%d status=%s batches=%d requests=%d lib=%s\n",
				batch.PID, batch.Status, batch.Batches, batch.Requests, batch.Lib)
		}
		for _, warning := range result.Warnings {
			fmt.Printf("WARN %s\n", warning)
		}
	}
	if reportErr != nil {
		return 6
	}
	return 0
}

func parsePIDList(value string) ([]int, error) {
	var pids []int
	seen := map[int]struct{}{}
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		pid, err := strconv.Atoi(part)
		if err != nil || pid <= 0 {
			return nil, fmt.Errorf("invalid pid %q", part)
		}
		if _, ok := seen[pid]; ok {
			continue
		}
		seen[pid] = struct{}{}
		pids = append(pids, pid)
	}
	return pids, nil
}
