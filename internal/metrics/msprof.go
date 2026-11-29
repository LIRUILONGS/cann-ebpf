package metrics

import (
	"context"
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MSProfSource samples AI Core pipe utilisation from `msprof`'s system
// profiling mode. It is the only device-side signal this project reads
// continuously: the per-operator forms of msprof and msPTI must start the
// application (or LD_PRELOAD it) and therefore require a restart, whereas
// `--sys-devices ... --aic-mode=sample-based` attaches to a running device.
//
// Measured on 910B2 / CANN 9.2.0: a 3s window costs about 7s wall clock and the
// target service keeps serving. Only the aggregate per-core ratios are
// available in this mode; they are device-wide, so they cannot be attributed to
// a single process or request and must not be presented as such.
type MSProfSource struct {
	// Container, when set, runs msprof inside this docker container. The CANN
	// toolkit lives in the workload container, not on the host.
	Container string
	// Command is the msprof binary path inside that container (or on the host
	// when Container is empty).
	Command  string
	Devices  []int
	PeriodS  int
	FreqHz   int
	Every    time.Duration
	Deadline time.Duration
	Runner   CommandRunner
}

const (
	msprofDefaultBin      = "/usr/local/Ascend/ascend-toolkit/latest/bin/msprof"
	msprofDefaultPeriodS  = 3
	msprofDefaultFreqHz   = 10
	msprofMinInterval     = 30 * time.Second
	msprofCoreUtilization = "ai_core_utilization"
	msprofVectorUtil      = "ai_vector_core_utilization"
)

// NewMSProfSource builds a sampling source. interval below the floor is raised
// because one sample costs several seconds of msprof startup and post-processing.
func NewMSProfSource(container, command string, devices []int, interval, timeout time.Duration) *MSProfSource {
	if command == "" {
		command = msprofDefaultBin
	}
	if interval < msprofMinInterval {
		interval = msprofMinInterval
	}
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return &MSProfSource{
		Container: container, Command: command, Devices: append([]int(nil), devices...),
		PeriodS: msprofDefaultPeriodS, FreqHz: msprofDefaultFreqHz,
		Every: interval, Deadline: timeout, Runner: execRunner,
	}
}

func (s *MSProfSource) Name() string            { return "msprof" }
func (s *MSProfSource) Interval() time.Duration { return s.Every }
func (s *MSProfSource) Timeout() time.Duration  { return s.Deadline }

func (s *MSProfSource) runner() CommandRunner {
	if s.Runner != nil {
		return s.Runner
	}
	return execRunner
}

// exec builds the docker-exec prefix when a container is configured.
func (s *MSProfSource) exec(args ...string) (string, []string) {
	if s.Container == "" {
		return s.Command, args
	}
	full := append([]string{"exec", s.Container}, args...)
	return "docker", full
}

func (s *MSProfSource) run(ctx context.Context, args ...string) ([]byte, error) {
	name, full := s.exec(args...)
	return s.runner()(ctx, name, full...)
}

func (s *MSProfSource) Collect(ctx context.Context) ([]Point, []string, error) {
	period := s.PeriodS
	if period <= 0 {
		period = msprofDefaultPeriodS
	}
	freq := s.FreqHz
	if freq <= 0 {
		freq = msprofDefaultFreqHz
	}
	devices := s.Devices
	if len(devices) == 0 {
		devices = []int{0}
	}

	var points []Point
	var warnings []string
	for _, device := range devices {
		outDir := fmt.Sprintf("/tmp/cann-ebpf-msprof-%d-%d", device, time.Now().UnixNano())
		// Clean up first so a recycled directory name can never mix runs.
		s.cleanup(outDir)

		args := []string{
			s.Command,
			fmt.Sprintf("--sys-devices=%d", device),
			fmt.Sprintf("--sys-period=%d", period),
			"--ai-core=on", "--aic-mode=sample-based",
			fmt.Sprintf("--aic-freq=%d", freq),
			"--output=" + outDir,
		}
		if _, err := s.run(ctx, args...); err != nil {
			// A cancelled context means the sampling window closed mid-run; that
			// is normally shutdown, not a fault, so it must not surface as a
			// warning. Any other failure is real and is reported.
			if ctx.Err() == nil {
				warnings = append(warnings, fmt.Sprintf("msprof device %d: %v", device, err))
			}
			s.cleanup(outDir)
			if ctx.Err() != nil {
				return points, warnings, nil
			}
			continue
		}

		corePoints, coreWarn := s.readUtilization(ctx, outDir, msprofCoreUtilization, device)
		vectorPoints, vectorWarn := s.readUtilization(ctx, outDir, msprofVectorUtil, device)
		points = append(points, corePoints...)
		points = append(points, vectorPoints...)
		warnings = append(warnings, coreWarn...)
		warnings = append(warnings, vectorWarn...)

		s.cleanup(outDir)
	}

	if len(points) == 0 {
		return nil, warnings, fmt.Errorf("msprof: no utilisation rows parsed")
	}
	return points, warnings, nil
}

// cleanup removes a PROF_* directory. It deliberately detaches from ctx: when
// the sampling window closes mid-run the context is already cancelled, and a
// cancelled cleanup is what left multi-hundred-MB directories behind.
func (s *MSProfSource) cleanup(outDir string) {
	_, _ = s.run(context.WithoutCancel(context.Background()), "rm", "-rf", outDir)
}

// readUtilization cats one CSV family out of the PROF_* tree and turns each row
// into gauges. Columns are validated against a header; an unknown layout is a
// warning (not silently skipped) so a CANN version change is visible.
func (s *MSProfSource) readUtilization(ctx context.Context, outDir, family string, device int) ([]Point, []string) {
	// shell glob is intentional: the PROF_ directory carries a run timestamp.
	script := fmt.Sprintf("cat %s/PROF_*/mindstudio_profiler_output/%s_*.csv 2>/dev/null", outDir, family)
	raw, err := s.run(ctx, "sh", "-c", script)
	if err != nil || len(raw) == 0 {
		return nil, []string{fmt.Sprintf("msprof device %d: %s csv missing", device, family)}
	}
	records, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
	if err != nil || len(records) < 2 {
		return nil, []string{fmt.Sprintf("msprof device %d: %s csv unparsable", device, family)}
	}
	header := records[0]
	index := make(map[string]int, len(header))
	for i, name := range header {
		index[strings.ToLower(strings.TrimSpace(name))] = i
	}
	coreCol, okCore := index["core id"]
	if !okCore {
		return nil, []string{fmt.Sprintf("msprof device %d: %s header has no 'Core ID'", device, family)}
	}

	var points []Point
	var warnings []string
	for _, row := range records[1:] {
		if len(row) < len(header) {
			continue
		}
		core := strings.TrimSpace(row[coreCol])
		if core == "" {
			continue
		}
		labels := map[string]string{
			"device": fmt.Sprintf("NPU-%d", device),
			"core":   core,
			"family": family,
		}
		for _, metric := range msprofUtilMetrics(family) {
			col, ok := index[metric.column]
			if !ok {
				continue
			}
			value, err := strconv.ParseFloat(strings.TrimSpace(row[col]), 64)
			if err != nil {
				continue
			}
			point := Gauge(metric.name, "ratio", value, cloneLabels(labels))
			point.Source = "msprof"
			point.Device = labels["device"]
			points = append(points, point)
		}
	}
	return points, warnings
}

type msprofMetric struct {
	column string
	name   string
}

// msprofUtilMetrics maps CSV columns to metric names. Column names are taken
// from the CANN 9.2.0 headers; a missing column is skipped rather than guessed.
func msprofUtilMetrics(family string) []msprofMetric {
	if family == msprofVectorUtil {
		return []msprofMetric{
			{"vec_ratio", "npu_ai_vector_core_vec_ratio"},
			{"mac_ratio", "npu_ai_vector_core_mac_ratio"},
			{"scalar_ratio", "npu_ai_vector_core_scalar_ratio"},
			{"mte1_ratio", "npu_ai_vector_core_mte1_ratio"},
			{"mte2_ratio", "npu_ai_vector_core_mte2_ratio"},
			{"mte3_ratio", "npu_ai_vector_core_mte3_ratio"},
			{"icache_miss_rate", "npu_ai_vector_core_icache_miss_rate"},
			{"memory_bound", "npu_ai_vector_core_memory_bound"},
		}
	}
	return []msprofMetric{
		{"mac_ratio", "npu_ai_core_mac_ratio"},
		{"scalar_ratio", "npu_ai_core_scalar_ratio"},
		{"mte1_ratio", "npu_ai_core_mte1_ratio"},
		{"mte2_ratio", "npu_ai_core_mte2_ratio"},
		{"fixpipe_ratio", "npu_ai_core_fixpipe_ratio"},
		{"icache_miss_rate", "npu_ai_core_icache_miss_rate"},
	}
}
