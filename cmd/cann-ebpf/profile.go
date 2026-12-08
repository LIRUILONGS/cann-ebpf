package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"cann-ebpf/internal/profile"
)

// stringList collects a repeatable flag.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*l = append(*l, part)
		}
	}
	return nil
}

// profileFlags are shared by `profile` and `profile diff` so the two commands
// cannot drift on view/filter semantics.
type profileFlags struct {
	inputs   stringList
	view     string
	stack    string
	measure  string
	format   string
	out      string
	noSpans  bool
	noDevice bool
	minValue int64
	category string
	function string
	kind     string
	batchID  string
	pidFlag  string
	top      int
}

func registerProfileFlags(fs *flag.FlagSet, flags *profileFlags) {
	fs.Var(&flags.inputs, "input", "run directory, runs root, or spans.jsonl/device.jsonl (repeatable)")
	fs.Var(&flags.inputs, "in", "alias for --input")
	fs.StringVar(&flags.view, "view", "function", "preset view: function|category|thread|batch|library|device|source|run")
	fs.StringVar(&flags.stack, "stack", "", "comma-separated stack dimensions (overrides the preset stack)")
	fs.StringVar(&flags.measure, "measure", "", "additive measure: wall|offcpu|futex|device|count (overrides the preset measure)")
	fs.StringVar(&flags.format, "format", "summary", "output format (summary|text|json|folded|pprof; diff: summary|text|json)")
	fs.StringVar(&flags.out, "out", "", "write output to this file instead of stdout")
	fs.BoolVar(&flags.noSpans, "no-spans", false, "exclude spans.jsonl evidence")
	fs.BoolVar(&flags.noDevice, "no-device", false, "exclude device.jsonl evidence")
	fs.Int64Var(&flags.minValue, "min-value", 0, "drop measured operations below this value (ns for time measures)")
	fs.StringVar(&flags.category, "category", "", "comma-separated category filter")
	fs.StringVar(&flags.function, "function", "", "comma-separated function filter")
	fs.StringVar(&flags.kind, "kind", "", "comma-separated kind filter")
	fs.StringVar(&flags.batchID, "batch", "", "batch_id filter (spans only)")
	fs.StringVar(&flags.pidFlag, "pid", "", "comma-separated PID filter")
	fs.IntVar(&flags.top, "top", 15, "maximum rows per ranking in summary/text output; 0 keeps all")
}

// resolveView validates and applies the flag overrides on top of a preset.
func resolveProfileView(flags profileFlags) (profile.View, error) {
	view, err := profile.Preset(flags.view)
	if err != nil {
		return profile.View{}, err
	}
	if strings.TrimSpace(flags.stack) != "" {
		dimensions := splitCSV(flags.stack)
		if len(dimensions) == 0 {
			return profile.View{}, fmt.Errorf("--stack must name at least one dimension")
		}
		view.Stack = dimensions
		view.Name = "custom"
	}
	if strings.TrimSpace(flags.measure) != "" {
		view.Measure = strings.TrimSpace(flags.measure)
	}
	// Overlay user filters on the preset filter instead of replacing it wholesale,
	// so a future preset default cannot be silently dropped.
	if categories := splitCSV(flags.category); len(categories) > 0 {
		view.Filter.Categories = categories
	}
	if functions := splitCSV(flags.function); len(functions) > 0 {
		view.Filter.Functions = functions
	}
	if kinds := splitCSV(flags.kind); len(kinds) > 0 {
		view.Filter.Kinds = kinds
	}
	if flags.minValue > 0 {
		view.Filter.MinValue = flags.minValue
	}
	if strings.TrimSpace(flags.batchID) != "" {
		view.Filter.BatchID = strings.TrimSpace(flags.batchID)
	}
	if strings.TrimSpace(flags.pidFlag) != "" {
		pids, err := parsePIDList(flags.pidFlag)
		if err != nil {
			return profile.View{}, err
		}
		view.Filter.PIDs = pids
	}
	if err := view.Validate(); err != nil {
		return profile.View{}, err
	}
	return view, nil
}

// loadProfileResult discovers runs, builds the profile, and maps evidence
// failures to the command exit codes:
//
//	3 = input is not evidence / no evidence found
//	4 = evidence read incomplete or I/O failure (partial result is still usable)
func loadProfileResult(flags profileFlags, view profile.View) (profile.Result, []string, int) {
	runs, discoverWarnings, err := profile.DiscoverRuns(flags.inputs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile: %v\n", err)
		switch {
		case errors.Is(err, os.ErrNotExist), errors.Is(err, profile.ErrNoEvidence), errors.Is(err, profile.ErrInvalidInput):
			return profile.Result{}, nil, 3
		default:
			return profile.Result{}, nil, 4
		}
	}
	loadOptions := profile.LoadOptions{Spans: !flags.noSpans, Device: !flags.noDevice}
	result, buildErr := profile.Build(runs, view, loadOptions)
	result.Warnings = append(result.Warnings, discoverWarnings...)
	for _, warning := range result.Warnings {
		fmt.Fprintf(os.Stderr, "profile: warn: %s\n", warning)
	}
	if buildErr != nil {
		fmt.Fprintf(os.Stderr, "profile: error: %v (partial profile written; treat as incomplete)\n", buildErr)
		return result, result.Warnings, 4
	}
	return result, result.Warnings, 0
}

func openProfileOutput(path string) (*os.File, func(), error) {
	if strings.TrimSpace(path) == "" {
		return os.Stdout, func() {}, nil
	}
	file, err := os.Create(path)
	if err != nil {
		return nil, nil, err
	}
	closer := func() {
		if closeErr := file.Close(); closeErr != nil {
			fmt.Fprintf(os.Stderr, "profile: close %s: %v\n", path, closeErr)
		}
	}
	return file, closer, nil
}

// cmdProfile builds a read-only semantic profile from completed evidence. It
// never attaches probes, never samples, and never rewrites the run directory:
// the profile is a query-time projection over spans.jsonl/device.jsonl.
func cmdProfile(args []string) int {
	if len(args) > 0 && args[0] == "diff" {
		return cmdProfileDiff(args[1:])
	}
	fs := flag.NewFlagSet("profile", flag.ContinueOnError)
	var flags profileFlags
	registerProfileFlags(fs, &flags)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(flags.inputs) == 0 {
		fmt.Fprintln(os.Stderr, "profile: --input is required")
		return 2
	}
	if flags.minValue < 0 {
		fmt.Fprintln(os.Stderr, "profile: --min-value must not be negative")
		return 2
	}
	if flags.top < 0 {
		fmt.Fprintln(os.Stderr, "profile: --top must not be negative")
		return 2
	}
	view, err := resolveProfileView(flags)
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile: %v\n", err)
		return 2
	}
	mode := strings.ToLower(strings.TrimSpace(flags.format))
	if mode == "" {
		mode = "summary"
	}
	switch mode {
	case "summary", "text", "json", "folded", "pprof":
	default:
		fmt.Fprintf(os.Stderr, "profile: unknown --format %q (want summary, text, json, folded, or pprof)\n", mode)
		return 2
	}

	result, _, exitCode := loadProfileResult(flags, view)

	output, closeOutput, err := openProfileOutput(flags.out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile: write %s: %v\n", flags.out, err)
		return 4
	}
	switch mode {
	case "summary", "text":
		err = profile.WriteTextTop(output, result, flags.top)
	case "json":
		err = profile.WriteJSON(output, result)
	case "folded":
		err = profile.WriteFolded(output, result)
	case "pprof":
		compress := strings.HasSuffix(strings.ToLower(flags.out), ".gz")
		err = profile.WritePProf(output, result, compress)
	}
	closeOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile: write %s: %v\n", flags.out, err)
		return 4
	}
	if strings.TrimSpace(flags.out) != "" {
		fmt.Printf("profile out=%s view=%s measure=%s runs=%d ops=%d measured=%d filtered=%d not_applicable=%d unmeasured=%d total=%d paths=%d completeness=%.1f%%\n",
			flags.out, profile.ViewName(view), view.Measure, len(result.Runs), result.Ops, result.Measured,
			result.Filtered, result.NotApplicable, result.Unmeasured, result.Total,
			len(result.Samples), profile.Completeness(result)*100)
	}
	return exitCode
}

// cmdProfileDiff compares two folded profiles built with identical view and
// measure. Both sides are loaded read-only; the command never modifies evidence.
func cmdProfileDiff(args []string) int {
	fs := flag.NewFlagSet("profile diff", flag.ContinueOnError)
	var flags profileFlags
	registerProfileFlags(fs, &flags)
	var baseInputs, candInputs stringList
	fs.Var(&baseInputs, "a", "baseline run directory, runs root, or evidence file (repeatable)")
	fs.Var(&candInputs, "b", "candidate run directory, runs root, or evidence file (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(baseInputs) == 0 || len(candInputs) == 0 {
		fmt.Fprintln(os.Stderr, "profile diff: --a and --b are required")
		return 2
	}
	if flags.minValue < 0 {
		fmt.Fprintln(os.Stderr, "profile diff: --min-value must not be negative")
		return 2
	}
	view, err := resolveProfileView(flags)
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile diff: %v\n", err)
		return 2
	}
	mode := strings.ToLower(strings.TrimSpace(flags.format))
	if mode == "" {
		mode = "summary"
	}
	switch mode {
	case "summary", "text", "json":
	default:
		fmt.Fprintf(os.Stderr, "profile diff: unknown --format %q (want summary, text, or json)\n", mode)
		return 2
	}

	baselineFlags := flags
	baselineFlags.inputs = baseInputs
	baseline, _, baseCode := loadProfileResult(baselineFlags, view)
	if baseCode == 3 {
		return 3
	}
	candidateFlags := flags
	candidateFlags.inputs = candInputs
	candidate, _, candCode := loadProfileResult(candidateFlags, view)
	if candCode == 3 {
		return 3
	}
	exitCode := 0
	if baseCode == 4 || candCode == 4 {
		exitCode = 4
	}

	diff, err := profile.Diff(baseline, candidate)
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile diff: %v\n", err)
		return 2
	}

	output, closeOutput, openErr := openProfileOutput(flags.out)
	if openErr != nil {
		fmt.Fprintf(os.Stderr, "profile diff: write %s: %v\n", flags.out, openErr)
		return 4
	}
	if mode == "json" {
		err = profile.WriteDiffJSON(output, diff)
	} else {
		err = profile.WriteDiffTextTop(output, diff, flags.top)
	}
	closeOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "profile diff: write %s: %v\n", flags.out, err)
		return 4
	}
	if strings.TrimSpace(flags.out) != "" {
		fmt.Printf("profile diff out=%s view=%s measure=%s baseline_total=%d candidate_total=%d delta=%d paths=%d regressions=%d improvements=%d\n",
			flags.out, profile.ViewName(view), view.Measure, diff.BaselineTotal, diff.CandidateTotal,
			diff.Delta, len(diff.Paths), len(diff.Regressions(0)), len(diff.Improvements(0)))
	}
	return exitCode
}

func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
