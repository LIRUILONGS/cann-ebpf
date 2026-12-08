// Package profile builds a read-only, query-time semantic profile from
// completed cann-ebpf evidence.
//
// The package is the analysis boundary between immutable JSONL evidence and
// consumers such as the CLI, pprof, and future reports:
//
//	evidence (spans.jsonl, device.jsonl)
//	  -> Op (uniform operation read model)
//	  -> View (predicate + stack dimensions + additive measure)
//	  -> Result (folded stacks)
//	  -> sinks (pprof, folded text, JSON summary)
//
// It never attaches probes, never rewrites evidence, and never invents a
// measurement that the producer did not record. An operation whose value was
// not sampled (for example offcpu_ns on a span captured with --blocking off) is
// counted as unmeasured instead of being treated as zero.
package profile

import (
	"fmt"
	"strconv"
	"strings"

	"cann-ebpf/internal/device"
	"cann-ebpf/internal/runlog"
)

// SchemaV1 is the JSON summary schema emitted by the profile command.
const SchemaV1 = "cann.profile.v1"

// Evidence sources.
const (
	SourceSpan   = "span"
	SourceDevice = "device"
)

// Additive measures. A measure must be additive across operations; ratios and
// gauges are deliberately not supported.
const (
	MeasureWall   = "wall"
	MeasureOffCPU = "offcpu"
	MeasureFutex  = "futex"
	MeasureDevice = "device"
	MeasureCount  = "count"
)

// Stack dimensions. Every dimension is a low-cardinality string derived from
// recorded evidence; no prompt, tensor, or payload field is exposed.
const (
	DimRun      = "run"
	DimSource   = "source"
	DimKind     = "kind"
	DimFunction = "function"
	DimCategory = "category"
	DimLibrary  = "library"
	DimThread   = "thread"
	DimPID      = "pid"
	DimTID      = "tid"
	DimDevice   = "device"
	DimStream   = "stream"
	DimBatch    = "batch"
	DimStatus   = "status"
	DimPhase    = "phase"
)

// Dimensions is the accepted stack-dimension set, in a stable order.
var Dimensions = []string{
	DimRun, DimSource, DimKind, DimFunction, DimCategory, DimLibrary,
	DimThread, DimPID, DimTID, DimDevice, DimStream, DimBatch, DimStatus, DimPhase,
}

// Measures is the accepted additive-measure set, in a stable order.
var Measures = []string{
	MeasureWall, MeasureOffCPU, MeasureFutex, MeasureDevice, MeasureCount,
}

// Op is one normalized, additive operation. It is deliberately a flat record:
// the read model must stay cheap to stream for runs with hundreds of thousands
// of spans.
type Op struct {
	Source     string
	RunID      string
	Kind       string
	Name       string
	Category   string
	Library    string
	Comm       string
	ThreadName string
	Phase      string
	PID        int
	TID        int
	DevID      int
	StreamID   int64
	BatchID    string
	Ret        *int64
	StartNS    int64
	EndNS      int64

	WallNS   int64
	OffCPUNS int64
	FutexNS  int64
	DeviceNS int64

	// Measured flags separate "sampled as 0" from "not sampled at all". A
	// false flag means the value must never be folded as zero.
	WallMeasured   bool
	OffCPUMeasured bool
	FutexMeasured  bool

	// HasDevice reports whether a real device id is known. Host spans record
	// dev_id with omitempty, so a zero value is indistinguishable from "no
	// device recorded"; only a non-zero host dev_id or a device-side record is
	// treated as known.
	HasDevice bool
}

// OpFromSpan converts a host span into an operation. Duration falls back to
// end-start when the producer did not write duration_ns; no value is invented.
func OpFromSpan(span runlog.Span) Op {
	start := span.StartNS
	if start <= 0 {
		start = span.TsNS
	}
	end := span.EndNS
	wall := span.DurationNS
	if wall <= 0 && end > start {
		wall = end - start
	}
	wallMeasured := wall > 0
	if wall < 0 {
		wall = 0
		wallMeasured = false
	}
	var ret *int64
	if span.Ret != nil {
		value := *span.Ret
		ret = &value
	}
	op := Op{
		Source:     SourceSpan,
		RunID:      span.RunID,
		Kind:       "span",
		Name:       span.Function,
		Category:   span.Category,
		Library:    span.Library,
		Comm:       span.Comm,
		ThreadName: span.ThreadName,
		Phase:      span.Phase,
		PID:        span.PID,
		TID:        span.TID,
		DevID:      span.DevID,
		BatchID:    span.BatchID,
		Ret:        ret,
		StartNS:    start,
		EndNS:      end,
		WallNS:     wall,

		WallMeasured: wallMeasured,
		HasDevice:    span.DevID != 0,
	}
	if span.OffCPUNS != nil {
		op.OffCPUNS = *span.OffCPUNS
		op.OffCPUMeasured = true
	}
	if span.FutexNS != nil {
		op.FutexNS = *span.FutexNS
		op.FutexMeasured = true
	}
	return op
}

// OpFromDevice converts one device-side record into an operation. Device
// records have no host wall time and no off-CPU sample; those measures are
// reported as not applicable rather than as zero.
func OpFromDevice(span device.Span) Op {
	name := span.Name
	if name == "" {
		name = span.Kind
	}
	duration := span.DurationNS
	if duration <= 0 && span.EndNS > span.StartNS {
		duration = span.EndNS - span.StartNS
	}
	if duration < 0 {
		duration = 0
	}
	return Op{
		Source:    SourceDevice,
		RunID:     span.RunID,
		Kind:      span.Kind,
		Name:      name,
		Category:  "device",
		PID:       span.PID,
		TID:       span.TID,
		DevID:     span.DeviceID,
		StreamID:  span.StreamID,
		StartNS:   span.StartNS,
		EndNS:     span.EndNS,
		DeviceNS:  duration,
		HasDevice: true,
	}
}

// Dim returns the value of one stack dimension. The second result reports
// whether the dimension name is known, which lets View.Validate reject typos.
func (o Op) Dim(name string) (string, bool) {
	switch name {
	case DimRun:
		return nonEmpty(o.RunID, "(unknown-run)"), true
	case DimSource:
		return nonEmpty(o.Source, "(unknown-source)"), true
	case DimKind:
		return nonEmpty(o.Kind, "(unknown-kind)"), true
	case DimFunction:
		return nonEmpty(o.Name, "(unknown-function)"), true
	case DimCategory:
		return nonEmpty(o.Category, "(uncategorized)"), true
	case DimLibrary:
		return nonEmpty(o.Library, "(unknown-library)"), true
	case DimThread:
		if o.ThreadName != "" {
			return o.ThreadName, true
		}
		if o.Comm != "" {
			return o.Comm, true
		}
		if o.TID == 0 {
			return "(no-tid)", true
		}
		return "tid:" + strconv.Itoa(o.TID), true
	case DimPID:
		if o.PID == 0 {
			return "(no-pid)", true
		}
		return strconv.Itoa(o.PID), true
	case DimTID:
		if o.TID == 0 {
			return "(no-tid)", true
		}
		return strconv.Itoa(o.TID), true
	case DimDevice:
		if !o.HasDevice {
			return "(unknown-device)", true
		}
		return "davinci" + strconv.Itoa(o.DevID), true
	case DimStream:
		return "stream:" + strconv.FormatInt(o.StreamID, 10), true
	case DimBatch:
		return nonEmpty(o.BatchID, "(no-batch)"), true
	case DimStatus:
		return o.status(), true
	case DimPhase:
		return nonEmpty(o.Phase, "(no-phase)"), true
	default:
		return "", false
	}
}

// Applies reports whether the measure is meaningful for this operation's
// source. It separates "not applicable" from "applicable but not sampled".
func (o Op) Applies(measure string) bool {
	switch measure {
	case MeasureWall, MeasureOffCPU, MeasureFutex:
		return o.Source == SourceSpan
	case MeasureDevice:
		return o.Source == SourceDevice
	case MeasureCount:
		return true
	default:
		return false
	}
}

// Measure returns the additive value and whether it was actually sampled. A
// false second result means the value is unknown, not zero.
func (o Op) Measure(name string) (int64, bool) {
	switch name {
	case MeasureWall:
		if o.Source != SourceSpan || !o.WallMeasured {
			return 0, false
		}
		return o.WallNS, true
	case MeasureOffCPU:
		if o.Source != SourceSpan || !o.OffCPUMeasured {
			return 0, false
		}
		return o.OffCPUNS, true
	case MeasureFutex:
		if o.Source != SourceSpan || !o.FutexMeasured {
			return 0, false
		}
		return o.FutexNS, true
	case MeasureDevice:
		if o.Source != SourceDevice {
			return 0, false
		}
		return o.DeviceNS, true
	case MeasureCount:
		return 1, true
	default:
		return 0, false
	}
}

// Unit returns the display/pprof unit for a measure.
func Unit(measure string) string {
	switch measure {
	case MeasureWall, MeasureOffCPU, MeasureFutex, MeasureDevice:
		return "nanoseconds"
	case MeasureCount:
		return "count"
	default:
		return ""
	}
}

func (o Op) status() string {
	if o.Ret == nil {
		return "(no-ret)"
	}
	if *o.Ret == 0 {
		return "ok"
	}
	return "error"
}

func nonEmpty(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// ValidateDimension reports whether name is a supported stack dimension.
func ValidateDimension(name string) error {
	for _, dimension := range Dimensions {
		if name == dimension {
			return nil
		}
	}
	return fmt.Errorf("unknown dimension %q (want one of %s)", name, strings.Join(Dimensions, ", "))
}

// ValidateMeasure reports whether name is a supported additive measure.
func ValidateMeasure(name string) error {
	for _, measure := range Measures {
		if name == measure {
			return nil
		}
	}
	return fmt.Errorf("unknown measure %q (want one of %s)", name, strings.Join(Measures, ", "))
}
