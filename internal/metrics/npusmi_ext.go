package metrics

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"

	"cann-ebpf/internal/hardware"
)

// npusmiExtendedTypeOrder is the fixed order the extended source runs the
// per-device `npu-smi info -t <type>` subcommands in. Order matters only for
// determinism of warnings; samples are merged by field.
var npusmiExtendedTypeOrder = []string{
	"usages",
	"common",
	"memory",
	"ecc",
	"ecc-enable",
	"volt",
	"pcie-err",
	"sensors",
}

// npusmiChipScopedTypes are the subcommands that require the chip id (-c 0).
// This npu-smi version rejects -c for -t common but requires it for -t sensors,
// so the flag cannot be added uniformly.
var npusmiChipScopedTypes = map[string]bool{
	"sensors": true,
	"hccs":    true,
}

// npusmiExtendedParsers maps a subcommand type to its text parser.
var npusmiExtendedParsers = map[string]func([]byte) (hardware.Sample, error){
	"usages":     hardware.ParseNPUSmiUsages,
	"common":     hardware.ParseNPUSmiCommon,
	"memory":     hardware.ParseNPUSmiMemory,
	"ecc":        hardware.ParseNPUSmiECC,
	"ecc-enable": hardware.ParseNPUSmiECCEnable,
	"volt":       hardware.ParseNPUSmiVolt,
	"pcie-err":   hardware.ParseNPUSmiPCIeErr,
	"sensors":    hardware.ParseNPUSmiSensors,
}

// NPUSmiExtendedSource collects the P0 hardware metrics that the single
// `npu-smi info` summary table does not expose: AICore/HBM clocks, HBM
// bandwidth utilisation, the eight ECC counters plus enable flag, voltage, and
// the five PCIe error counters.
//
// It runs several `-t` subcommands per device (about 0.5 s each), so its default
// interval is 30 s rather than the 5 s used by NPUSmiSource. A failure of one
// subcommand is a warning, not a fatal error: the other families are still
// emitted.
//
// It deliberately does not collect HCCS here: HCCS has a separate passive
// source (NPUSmiHCCSSource). It also does not collect fan speed (the 910B2 has
// no NPU fan), and it never fabricates absolute HBM GB/s from the utilisation
// percentage.
type NPUSmiExtendedSource struct {
	Command  string
	Devices  []int // optional; discovered from `npu-smi info` when empty
	Types    []string
	Every    time.Duration
	Deadline time.Duration
	Runner   CommandRunner

	// Topology is static; collect it once and reuse.
	topoOnce   bool
	topoPoints []Point
}

// NewNPUSmiExtendedSource creates an extended npu-smi source. command may be
// empty to use PATH; devices may be empty to auto-discover. types may be empty
// to run every supported family.
func NewNPUSmiExtendedSource(command string, devices []int, types []string, interval, timeout time.Duration) *NPUSmiExtendedSource {
	if command == "" {
		command = "npu-smi"
	}
	if interval <= 0 || interval < 10*time.Second {
		interval = 30 * time.Second
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &NPUSmiExtendedSource{
		Command: command, Devices: devices, Types: types,
		Every: interval, Deadline: timeout, Runner: execRunner,
	}
}

func (s *NPUSmiExtendedSource) Name() string            { return "npu-smi-ext" }
func (s *NPUSmiExtendedSource) Interval() time.Duration { return s.Every }
func (s *NPUSmiExtendedSource) Timeout() time.Duration  { return s.Deadline }

func (s *NPUSmiExtendedSource) types() []string {
	if len(s.Types) == 0 {
		return npusmiExtendedTypeOrder
	}
	var ordered []string
	for _, name := range npusmiExtendedTypeOrder {
		for _, want := range s.Types {
			if want == name {
				ordered = append(ordered, name)
				break
			}
		}
	}
	return ordered
}

func (s *NPUSmiExtendedSource) Collect(ctx context.Context) ([]Point, []string, error) {
	runner := s.Runner
	if runner == nil {
		runner = execRunner
	}
	types := s.types()
	if len(types) == 0 {
		return nil, nil, fmt.Errorf("npu-smi extended: no supported types requested")
	}
	var warnings []string

	devices := append([]int(nil), s.Devices...)
	if len(devices) == 0 {
		raw, err := runner(ctx, s.Command, "info")
		if err != nil {
			return nil, nil, fmt.Errorf("npu-smi info: %w", err)
		}
		summary, err := hardware.ParseNPUSmiInfo(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("npu-smi info parse: %w", err)
		}
		for _, sample := range summary {
			devices = append(devices, sample.DeviceID)
		}
	}

	// Devices are collected concurrently. Sequential collection runs
	// len(types)*len(devices) npu-smi processes (7 x 8 = 56, roughly 30s), which
	// overruns the sample deadline and silently truncates the last device --
	// observed as `npu-smi -t pcie-err -i 7: signal: killed`, leaving 7 of 8
	// cards with PCIe values. A bounded worker pool keeps one slow device from
	// dropping the others and surfaces per-device failures explicitly.
	if !s.topoOnce {
		wanted := make(map[int]bool, len(devices))
		for _, device := range devices {
			wanted[device] = true
		}
		topoPoints, topoWarn := collectTopo(ctx, runner, s.Command, wanted)
		s.topoPoints = topoPoints
		warnings = append(warnings, topoWarn...)
		s.topoOnce = true
	}

	const maxParallel = 4
	sem := make(chan struct{}, maxParallel)
	var mu sync.Mutex
	var wg sync.WaitGroup
	samples := make([]hardware.Sample, len(devices))
	parsed := make([]bool, len(devices))
	var procMemPoints []Point
	for index, device := range devices {
		wg.Add(1)
		go func(index, device int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			base := hardware.Sample{Schema: hardware.SampleSchemaV1, DeviceID: device, Source: "npu-smi"}
			parsedAny := false
			local := make([]string, 0, len(types))
			for _, subcommand := range types {
				parse := npusmiExtendedParsers[subcommand]
				args := []string{"info", "-t", subcommand, "-i", strconv.Itoa(device)}
				if npusmiChipScopedTypes[subcommand] {
					args = append(args, "-c", "0")
				}
				raw, err := runner(ctx, s.Command, args...)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					local = append(local, fmt.Sprintf("npu-smi -t %s -i %d: %v", subcommand, device, err))
					continue
				}
				parsedOne, err := parse(raw)
				if err != nil {
					local = append(local, fmt.Sprintf("npu-smi -t %s -i %d parse: %v", subcommand, device, err))
					continue
				}
				hardware.MergeSample(&base, parsedOne)
				parsedAny = true
			}

			procPoints, procWarn := collectProcMem(ctx, runner, s.Command, device)
			local = append(local, procWarn...)

			mu.Lock()
			samples[index] = base
			parsed[index] = parsedAny
			procMemPoints = append(procMemPoints, procPoints...)
			warnings = append(warnings, local...)
			mu.Unlock()
		}(index, device)
	}
	wg.Wait()

	collected := samples[:0]
	for index := range samples {
		if parsed[index] {
			collected = append(collected, samples[index])
		}
	}
	if len(collected) == 0 {
		return nil, warnings, fmt.Errorf("npu-smi extended: no device metrics parsed")
	}
	if len(collected) != len(devices) {
		warnings = append(warnings, fmt.Sprintf(
			"npu-smi extended: %d of %d devices produced data; missing devices are absent, not zero",
			len(collected), len(devices)))
	}
	points := hardwareSamplesToPoints("npu-smi", collected)
	points = append(points, procMemPoints...)
	points = append(points, s.topoPoints...)
	return points, warnings, nil
}

// procMemLine matches `Process id:2796550 Process name:orinfer  Process memory(MB):57596`.
var procMemLine = regexp.MustCompile(`Process id:(\d+)\s+Process name:(\S+)\s+Process memory\(MB\):(\d+)`)

// collectProcMem reads `npu-smi info -t proc-mem -i N -c 0`.
//
// The per-process HBM footprint is the only place npu-smi attributes memory to a
// process; it is emitted as bytes under a pid/process label so it can be joined
// with the process metrics. A missing or empty result is not an error: a device
// with no running process legitimately reports nothing.
func collectProcMem(ctx context.Context, runner CommandRunner, command string, device int) ([]Point, []string) {
	raw, err := runner(ctx, command, "info", "-t", "proc-mem", "-i", strconv.Itoa(device), "-c", "0")
	if err != nil {
		return nil, []string{fmt.Sprintf("npu-smi -t proc-mem -i %d: %v", device, err)}
	}
	var points []Point
	for _, match := range procMemLine.FindAllStringSubmatch(string(raw), -1) {
		mb, convErr := strconv.ParseFloat(match[3], 64)
		if convErr != nil {
			continue
		}
		point := Gauge("npu_process_memory_bytes", "bytes", mb*1024*1024, map[string]string{
			"pid": match[1], "process": match[2], "device": fmt.Sprintf("NPU-%d", device),
		})
		point.Source = "npu-smi"
		point.Device = fmt.Sprintf("NPU-%d", device)
		points = append(points, point)
	}
	return points, nil
}
