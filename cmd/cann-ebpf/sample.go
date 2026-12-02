package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cann-ebpf/internal/metrics"
)

type repeatStrings []string

func (r *repeatStrings) String() string { return strings.Join(*r, ",") }

func (r *repeatStrings) Set(value string) error {
	*r = append(*r, value)
	return nil
}

type repeatInts []int

func (r *repeatInts) String() string {
	parts := make([]string, len(*r))
	for i, value := range *r {
		parts[i] = strconv.Itoa(value)
	}
	return strings.Join(parts, ",")
}

func (r *repeatInts) Set(value string) error {
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("invalid integer %q", value)
	}
	*r = append(*r, parsed)
	return nil
}

type prometheusSpec struct {
	Name string
	URL  string
}

type sampleConfig struct {
	Out             string
	Interval        time.Duration
	Duration        time.Duration
	Driver          bool
	Memory          bool
	Network         bool
	DCMI            bool
	NPUSMI          bool
	NPUSMIExt       bool
	DCMIExt         bool
	DCMIExtInterval time.Duration
	HCCS            bool
	HCCSInterval    time.Duration
	MSProf          bool
	MSProfContainer string
	MSProfInterval  time.Duration
	MSProfDevices   []int
	System          bool
	PIDs            []int
	Cgroups         []string
	Prometheus      []prometheusSpec
	Include         []string
	JSON            bool
}

// cmdSample implements `cann-ebpf sample`, the independent metrics collector.
// It is intentionally separate from cmdMetrics, which exports a completed run.
func cmdSample(args []string) int {
	config, err := parseSampleArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sample: %v\n", err)
		return 2
	}
	sources, err := buildSampleSources(config)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sample: %v\n", err)
		return 4
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, runErr := metrics.Run(ctx, metrics.Options{
		OutDir:      config.Out,
		Interval:    config.Interval,
		Duration:    config.Duration,
		Sources:     sources,
		ToolVersion: toolVersion,
	})
	if config.JSON {
		writeJSON(sampleSummary{
			Out: result.OutDir, Metrics: result.MetricsPath, Meta: result.MetaPath,
			Points: result.Points, Status: result.Status, Bytes: result.Bytes,
			SHA256: result.SHA256, Warnings: result.Warnings,
		})
	} else {
		fmt.Printf("sample out=%s points=%d status=%s bytes=%d sha256=%s\n",
			result.OutDir, result.Points, result.Status, result.Bytes, result.SHA256)
		for _, warning := range result.Warnings {
			fmt.Printf("  WARN %s\n", warning)
		}
	}
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "sample: %v\n", runErr)
		return 4
	}
	return 0
}

type sampleSummary struct {
	Out      string   `json:"out"`
	Metrics  string   `json:"metrics"`
	Meta     string   `json:"meta"`
	Points   int      `json:"points"`
	Status   string   `json:"status"`
	Bytes    int64    `json:"bytes"`
	SHA256   string   `json:"sha256"`
	Warnings []string `json:"warnings,omitempty"`
}

func parseSampleArgs(args []string) (*sampleConfig, error) {
	fs := flag.NewFlagSet("sample", flag.ContinueOnError)
	out := fs.String("out", "", "output directory for metrics.jsonl and metrics.meta.json (required)")
	interval := fs.Duration("interval", time.Second, "base sampling interval")
	duration := fs.Duration("duration", 0, "collection duration; 0 means until SIGINT/SIGTERM")
	dcmi := fs.Bool("dcmi", false, "sample the dcmi_probe backend")
	driver := fs.Bool("driver", false, "sample NPU driver-layer eBPF metrics (kprobes + ioctl tracepoints; requires --pid)")
	memory := fs.Bool("memory", false, "sample memory/IOMMU eBPF metrics: memcpy size mix, IOVA alloc/free paths, rcache hit rate, allocation mode (requires --pid)")
	network := fs.Bool("network", false, "sample network eBPF metrics: tcp send/recv, retransmit, loss, dev_queue_xmit (requires --pid)")
	npuSMI := fs.Bool("npu-smi", false, "sample npu-smi info (minimum interval 5s)")
	npuSMIExt := fs.Bool("npu-smi-ext", false, "sample extended npu-smi fields: clocks, HBM bandwidth util, ECC, voltage, PCIe errors (30s interval)")
	dcmiExt := fs.Bool("dcmi-ext", false, "sample extended DCMI fields: AIVector/AICPU/CtrlCPU/NPU utilisation, clocks, HBM bandwidth/temperature, ECC, voltage, PCIe errors, health error count (10s interval)")
	dcmiExtInterval := fs.Duration("dcmi-ext-interval", 10*time.Second, "DCMI extended sampling interval (minimum 5s)")
	hccs := fs.Bool("hccs", false, "sample passive HCCS lane counters via npu-smi info -t hccs -i N -c 0 (30s interval)")
	hccsInterval := fs.Duration("hccs-interval", 30*time.Second, "HCCS passive sampling interval (minimum 10s; 10s is diagnostic only)")
	msprof := fs.Bool("msprof", false, "sample AI Core pipe utilisation via msprof system profiling (sample-based; attaches to a running device, no restart)")
	msprofContainer := fs.String("msprof-container", "", "docker container that holds the CANN toolkit (msprof runs inside it); empty runs msprof on the host")
	msprofInterval := fs.Duration("msprof-interval", 60*time.Second, "msprof sampling interval (minimum 30s)")
	msprofDevices := fs.String("msprof-devices", "", "comma separated device ids for msprof (empty = 0..7)")
	system := fs.Bool("system", false, "sample host metrics from procfs and sysfs")
	var pids repeatInts
	fs.Var(&pids, "pid", "process id to sample from /proc (repeatable)")
	var cgroups repeatStrings
	fs.Var(&cgroups, "cgroup", "cgroup v2 path to sample (repeatable)")
	var prometheus repeatStrings
	fs.Var(&prometheus, "prometheus", "Prometheus endpoint as [name=]http(s)://host/metrics (repeatable)")
	var include repeatStrings
	fs.Var(&include, "include", "Prometheus metric-name allowlist regex (repeatable)")
	jsonOut := fs.Bool("json", false, "print a JSON result summary")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if strings.TrimSpace(*out) == "" {
		return nil, fmt.Errorf("--out is required")
	}
	if *interval <= 0 {
		return nil, fmt.Errorf("--interval must be > 0")
	}
	if *duration < 0 {
		return nil, fmt.Errorf("--duration must be >= 0")
	}
	if *dcmiExtInterval <= 0 {
		return nil, fmt.Errorf("--dcmi-ext-interval must be > 0")
	}
	if *hccsInterval <= 0 {
		return nil, fmt.Errorf("--hccs-interval must be > 0")
	}
	if *msprofInterval <= 0 {
		return nil, fmt.Errorf("--msprof-interval must be > 0")
	}
	var msprofDeviceIDs []int
	for _, raw := range strings.Split(*msprofDevices, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		id, err := strconv.Atoi(raw)
		if err != nil || id < 0 {
			return nil, fmt.Errorf("--msprof-devices: invalid device id %q", raw)
		}
		msprofDeviceIDs = append(msprofDeviceIDs, id)
	}
	for _, pattern := range include {
		if _, err := regexp.Compile(pattern); err != nil {
			return nil, fmt.Errorf("--include %q: %w", pattern, err)
		}
	}
	var specs []prometheusSpec
	for _, value := range prometheus {
		spec, err := parsePrometheusSpec(value)
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	for _, pid := range pids {
		if pid <= 0 {
			return nil, fmt.Errorf("--pid must be positive, got %d", pid)
		}
	}
	return &sampleConfig{
		Out: *out, Interval: *interval, Duration: *duration,
		Driver: *driver,
		Memory: *memory, Network: *network,
		DCMI: *dcmi, DCMIExt: *dcmiExt, DCMIExtInterval: *dcmiExtInterval,
		NPUSMI: *npuSMI, NPUSMIExt: *npuSMIExt, HCCS: *hccs, HCCSInterval: *hccsInterval,
		MSProf: *msprof, MSProfContainer: *msprofContainer, MSProfInterval: *msprofInterval, MSProfDevices: msprofDeviceIDs,
		System: *system, PIDs: append([]int(nil), pids...),
		Cgroups: append([]string(nil), cgroups...), Prometheus: specs,
		Include: append([]string(nil), include...), JSON: *jsonOut,
	}, nil
}

func parsePrometheusSpec(value string) (prometheusSpec, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return prometheusSpec{}, fmt.Errorf("--prometheus value must not be empty")
	}
	name := ""
	rawURL := value
	if equal := strings.Index(value, "="); equal > 0 && !strings.Contains(value[:equal], "://") {
		name = strings.TrimSpace(value[:equal])
		rawURL = strings.TrimSpace(value[equal+1:])
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return prometheusSpec{}, fmt.Errorf("--prometheus %q: %w", value, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return prometheusSpec{}, fmt.Errorf("--prometheus %q: scheme must be http or https", value)
	}
	if parsed.Host == "" {
		return prometheusSpec{}, fmt.Errorf("--prometheus %q: host is required", value)
	}
	if name == "" {
		name = strings.NewReplacer(":", "_", ".", "_").Replace(parsed.Host)
	}
	return prometheusSpec{Name: name, URL: rawURL}, nil
}

func buildSampleSources(config *sampleConfig) ([]metrics.Source, error) {
	explicit := config.Driver || config.DCMI || config.DCMIExt || config.NPUSMI || config.NPUSMIExt || config.HCCS || config.MSProf || config.System || len(config.PIDs) > 0 || len(config.Cgroups) > 0 || len(config.Prometheus) > 0
	useDCMI := config.DCMI && !config.DCMIExt
	useDCMIExt := config.DCMIExt
	useNPUSMI := config.NPUSMI
	probe := ""
	if !explicit {
		var ok bool
		probe, ok = metrics.ResolveDCMIProbe()
		if ok {
			useDCMI = true
		} else if _, err := exec.LookPath("npu-smi"); err == nil {
			useNPUSMI = true
		} else {
			return nil, fmt.Errorf("no metrics source available: dcmi_probe and npu-smi are both missing")
		}
	}
	if (useDCMI || useDCMIExt) && probe == "" {
		var ok bool
		probe, ok = metrics.ResolveDCMIProbe()
		if !ok {
			// One missing optional helper must not abort a capture that asked for
			// many sources; drop DCMI and say so.
			fmt.Fprintln(os.Stderr, "sample: dcmi_probe not found: DCMI metrics skipped (set CANN_DCMI_PROBE to enable)")
			useDCMI = false
			useDCMIExt = false
		}
	}
	if useNPUSMI || config.NPUSMIExt || config.HCCS {
		if _, err := exec.LookPath("npu-smi"); err != nil {
			return nil, fmt.Errorf("npu-smi not found in PATH: %w", err)
		}
	}
	var sources []metrics.Source
	if useDCMI {
		sources = append(sources, metrics.NewDCMISource(probe, config.Interval, 2*time.Second))
	}
	if useDCMIExt {
		sources = append(sources, metrics.NewDCMISourceExtended(probe, config.DCMIExtInterval, 10*time.Second))
	}
	if useNPUSMI {
		sources = append(sources, metrics.NewNPUSmiSource("npu-smi", config.Interval, 5*time.Second))
	}
	if config.NPUSMIExt {
		// Extended fields require several per-device -t queries; 30s keeps the
		// 10s/8-card overhead from dominating the sampling window.
		sources = append(sources, metrics.NewNPUSmiExtendedSource("npu-smi", nil, nil, 30*time.Second, 60*time.Second))
	}
	if config.HCCS {
		// HCCS hccs is passive counter reading, not the active hccs-bw profile.
		sources = append(sources, metrics.NewNPUSmiHCCSSource("npu-smi", nil, config.HCCSInterval, 60*time.Second))
	}
	// Platform identity is always recorded: without the driver/firmware/kernel
	// versions a run's numbers are not comparable across upgrades.
	sources = append(sources, metrics.NewPlatformSource("", "", 60*time.Second, 5*time.Second))
	if config.MSProf {
		// msprof system profiling attaches to a running device via the CANN
		// toolkit, which normally lives inside the workload container.
		sources = append(sources, metrics.NewMSProfSource(config.MSProfContainer, "", config.MSProfDevices, config.MSProfInterval, 120*time.Second))
	}
	if len(config.PIDs) > 0 {
		sources = append(sources, metrics.NewProcSource(config.PIDs, "/proc", config.Interval, 2*time.Second))
	}
	if len(config.Cgroups) > 0 {
		sources = append(sources, metrics.NewCgroupSource(config.Cgroups, config.Interval, 2*time.Second))
	}
	if config.System {
		sources = append(sources, metrics.NewSystemSource("/proc", "/sys", config.Interval, 2*time.Second))
	}
	if config.Driver {
		if len(config.PIDs) == 0 {
			return nil, fmt.Errorf("--driver requires at least one --pid")
		}
		sources = append(sources, metrics.NewDriverEBPFSource(config.PIDs, config.Interval, 3*time.Second))
	}
	if config.Memory {
		// Memory/IOMMU probes are uprobes on CANN userspace symbols plus kprobes
		// on the IOMMU core, so they need the workload PID to scope the uprobes.
		if len(config.PIDs) == 0 {
			return nil, fmt.Errorf("--memory requires at least one --pid")
		}
		sources = append(sources, metrics.NewMemNetEBPFSource(config.PIDs, config.Interval, 3*time.Second))
	}
	if config.Network {
		if len(config.PIDs) == 0 {
			return nil, fmt.Errorf("--network requires at least one --pid")
		}
		sources = append(sources, metrics.NewNetEBPFSource(config.PIDs, config.Interval, 3*time.Second))
	}
	for _, spec := range config.Prometheus {
		source, err := metrics.NewPrometheusSource(metrics.PrometheusConfig{
			Name: spec.Name, URL: spec.URL, Include: config.Include,
		}, config.Interval, 2*time.Second)
		if err != nil {
			return nil, err
		}
		sources = append(sources, source)
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("no metrics source configured")
	}
	return sources, nil
}
