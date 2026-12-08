package profile

import (
	"fmt"
	"sort"
	"strings"
)

// Filter is a low-cardinality predicate applied before folding. Empty slices
// and empty strings mean "no constraint". Matching is exact and case-sensitive
// so a filter can never silently widen the evidence set.
type Filter struct {
	Sources    []string `json:"sources,omitempty"`
	Kinds      []string `json:"kinds,omitempty"`
	Categories []string `json:"categories,omitempty"`
	Functions  []string `json:"functions,omitempty"`
	PIDs       []int    `json:"pids,omitempty"`
	BatchID    string   `json:"batch_id,omitempty"`
	// MinValue drops measured operations whose measure is below this value.
	// For time measures the unit is nanoseconds; for count it is the count.
	MinValue int64 `json:"min_value,omitempty"`
}

// Match reports whether an operation passes the filter.
func (f Filter) Match(op Op) bool {
	if len(f.Sources) > 0 && !containsString(f.Sources, op.Source) {
		return false
	}
	if len(f.Kinds) > 0 && !containsString(f.Kinds, op.Kind) {
		return false
	}
	if len(f.Categories) > 0 && !containsString(f.Categories, op.Category) {
		return false
	}
	if len(f.Functions) > 0 && !containsString(f.Functions, op.Name) {
		return false
	}
	if len(f.PIDs) > 0 && !containsInt(f.PIDs, op.PID) {
		return false
	}
	if f.BatchID != "" && op.BatchID != f.BatchID {
		return false
	}
	return true
}

// Validate rejects impossible filters instead of letting them match nothing.
// It checks the closed sets (sources are span/device, pids positive, min_value
// non-negative). Kinds, categories, and functions are open string labels from
// evidence, so a typo there selects nothing by design and cannot be validated
// here.
func (f Filter) Validate() error {
	for _, source := range f.Sources {
		if source != SourceSpan && source != SourceDevice {
			return fmt.Errorf("unknown source %q (want %s or %s)", source, SourceSpan, SourceDevice)
		}
	}
	for _, pid := range f.PIDs {
		if pid <= 0 {
			return fmt.Errorf("pid must be positive, got %d", pid)
		}
	}
	if f.MinValue < 0 {
		return fmt.Errorf("min_value must not be negative")
	}
	return nil
}

// View maps operations onto a frame path and selects one additive measure.
// The path is chosen at query time and never changes the stored evidence.
type View struct {
	Name    string   `json:"name,omitempty"`
	Stack   []string `json:"stack"`
	Measure string   `json:"measure"`
	Filter  Filter   `json:"filter,omitempty"`
}

// Preset returns a built-in view with a sensible measure. Callers may override
// Stack and Measure after loading the preset.
func Preset(name string) (View, error) {
	switch strings.TrimSpace(name) {
	case "", "function":
		return View{Name: "function", Stack: []string{DimCategory, DimFunction}, Measure: MeasureWall}, nil
	case "category":
		return View{Name: "category", Stack: []string{DimCategory}, Measure: MeasureWall}, nil
	case "thread":
		return View{Name: "thread", Stack: []string{DimPID, DimThread, DimFunction}, Measure: MeasureWall}, nil
	case "batch":
		return View{Name: "batch", Stack: []string{DimBatch, DimFunction}, Measure: MeasureWall}, nil
	case "library":
		return View{Name: "library", Stack: []string{DimLibrary, DimFunction}, Measure: MeasureWall}, nil
	case "device":
		return View{Name: "device", Stack: []string{DimDevice, DimKind, DimFunction}, Measure: MeasureDevice}, nil
	case "source":
		return View{Name: "source", Stack: []string{DimSource, DimKind}, Measure: MeasureCount}, nil
	case "run":
		return View{Name: "run", Stack: []string{DimRun, DimCategory, DimFunction}, Measure: MeasureWall}, nil
	default:
		return View{}, fmt.Errorf("unknown view %q (want function, category, thread, batch, library, device, source, or run)", name)
	}
}

// Validate checks dimensions, measure, and filter before any evidence is read.
func (v View) Validate() error {
	if len(v.Stack) == 0 {
		return fmt.Errorf("stack must contain at least one dimension")
	}
	seen := make(map[string]struct{}, len(v.Stack))
	for _, dimension := range v.Stack {
		if err := ValidateDimension(dimension); err != nil {
			return err
		}
		if _, duplicate := seen[dimension]; duplicate {
			return fmt.Errorf("duplicate stack dimension %q", dimension)
		}
		seen[dimension] = struct{}{}
	}
	if err := ValidateMeasure(v.Measure); err != nil {
		return err
	}
	return v.Filter.Validate()
}

// Path projects an operation onto its frame path. Frames are rendered as
// "dimension:value" so different dimensions cannot collide, even when two
// values share the same text. The frame separator is ";", so a literal ";"
// inside a value is rewritten to "," to keep the folded path unambiguous.
func (v View) Path(op Op) string {
	parts := make([]string, 0, len(v.Stack))
	for _, dimension := range v.Stack {
		value, _ := op.Dim(dimension)
		if value == "" {
			value = "(none)"
		}
		value = strings.ReplaceAll(value, ";", ",")
		parts = append(parts, dimension+":"+value)
	}
	return strings.Join(parts, ";")
}

// Result is one folded profile. Samples maps a frame path to an additive value.
// The counters make the provenance of an empty or partial result explicit.
type Result struct {
	View    View   `json:"view"`
	Measure string `json:"measure"`
	Total   int64  `json:"total"`
	Ops     int64  `json:"ops"`

	Measured      int64 `json:"measured_ops"`
	Filtered      int64 `json:"filtered_ops"`
	NotApplicable int64 `json:"not_applicable_ops"`
	Unmeasured    int64 `json:"unmeasured_ops"`
	BelowMin      int64 `json:"below_min_ops"`

	Samples  map[string]int64 `json:"samples"`
	Runs     []string         `json:"runs"`
	Warnings []string         `json:"warnings"`
}

// NewResult returns an initialized Result for a validated view.
func NewResult(view View) Result {
	return Result{View: view, Measure: view.Measure, Samples: map[string]int64{}}
}

// add folds one operation into the result.
func (r *Result) add(op Op) {
	r.Ops++
	if !r.View.Filter.Match(op) {
		r.Filtered++
		return
	}
	if !op.Applies(r.Measure) {
		r.NotApplicable++
		return
	}
	value, measured := op.Measure(r.Measure)
	if !measured {
		r.Unmeasured++
		return
	}
	if value < r.View.Filter.MinValue {
		r.BelowMin++
		return
	}
	path := r.View.Path(op)
	r.Samples[path] += value
	r.Total += value
	r.Measured++
}

// PathValue is one folded stack and its additive value.
type PathValue struct {
	Path  string `json:"path"`
	Value int64  `json:"value"`
}

// FrameValue is one frame aggregated across folded stacks.
type FrameValue struct {
	Frame string `json:"frame"`
	Value int64  `json:"value"`
}

// SortedPaths returns folded stacks ordered by value (descending) and then by
// path, so every output is deterministic.
func (r Result) SortedPaths() []PathValue {
	paths := make([]PathValue, 0, len(r.Samples))
	for path, value := range r.Samples {
		paths = append(paths, PathValue{Path: path, Value: value})
	}
	sort.Slice(paths, func(i, j int) bool {
		if paths[i].Value != paths[j].Value {
			return paths[i].Value > paths[j].Value
		}
		return paths[i].Path < paths[j].Path
	})
	return paths
}

// TopPaths returns at most n folded stacks. n <= 0 returns all of them.
func (r Result) TopPaths(n int) []PathValue {
	paths := r.SortedPaths()
	if n > 0 && len(paths) > n {
		return paths[:n]
	}
	return paths
}

// TopLeaves aggregates only the innermost frame of each folded stack. This is
// the exclusive view: a parent frame is not credited with its children's time.
func (r Result) TopLeaves(n int) []FrameValue {
	totals := make(map[string]int64)
	for path, value := range r.Samples {
		leaf := path
		if index := strings.LastIndex(path, ";"); index >= 0 {
			leaf = path[index+1:]
		}
		totals[leaf] += value
	}
	frames := make([]FrameValue, 0, len(totals))
	for frame, value := range totals {
		frames = append(frames, FrameValue{Frame: frame, Value: value})
	}
	sort.Slice(frames, func(i, j int) bool {
		if frames[i].Value != frames[j].Value {
			return frames[i].Value > frames[j].Value
		}
		return frames[i].Frame < frames[j].Frame
	})
	if n > 0 && len(frames) > n {
		return frames[:n]
	}
	return frames
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func containsInt(values []int, want int) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
