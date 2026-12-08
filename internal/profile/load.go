package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"cann-ebpf/internal/device"
	"cann-ebpf/internal/runlog"
)

// Run is one evidence directory discovered from the command line.
type Run struct {
	Dir      string           `json:"dir"`
	RunID    string           `json:"run_id"`
	Manifest *runlog.Manifest `json:"-"`
}

const (
	spansFile  = "spans.jsonl"
	deviceFile = "device.jsonl"
)

// ErrNoEvidence means none of the inputs contained spans.jsonl or device.jsonl.
// Callers map it to "evidence missing" rather than an I/O failure.
var ErrNoEvidence = errors.New("no evidence runs found")

// ErrInvalidInput means the input shape is wrong: a file that is not
// spans.jsonl/device.jsonl, or a directory tree with no evidence below it.
var ErrInvalidInput = errors.New("invalid evidence input")

// LoadOptions selects which evidence streams participate. The zero value reads
// nothing: callers must opt in explicitly, so a mis-set flag can never cause the
// profile to read evidence the user asked to exclude.
type LoadOptions struct {
	Spans  bool
	Device bool
}

// DiscoverRuns expands inputs into evidence runs. An input may be:
//
//   - a run directory containing spans.jsonl and/or device.jsonl;
//   - a runs root whose immediate subdirectories are runs;
//   - a spans.jsonl or device.jsonl file (its parent directory is the run).
//
// Duplicate directories (including case variants on a case-insensitive
// filesystem) are removed by inode identity, and runs are ordered by run id then
// path so a multi-run profile is deterministic.
func DiscoverRuns(inputs []string) ([]Run, []string, error) {
	if len(inputs) == 0 {
		return nil, nil, fmt.Errorf("no input paths")
	}
	var warnings []string
	type seenDir struct {
		path string
		info os.FileInfo
	}
	var seen []seenDir
	var runs []Run
	seenRunIDs := map[string]string{}

	add := func(dir string) error {
		absolute, err := filepath.Abs(dir)
		if err != nil {
			absolute = filepath.Clean(dir)
		}
		info, statErr := os.Stat(absolute)
		if statErr != nil {
			return fmt.Errorf("stat %s: %w", absolute, statErr)
		}
		for _, previous := range seen {
			if os.SameFile(previous.info, info) {
				return nil
			}
		}
		seen = append(seen, seenDir{path: absolute, info: info})

		run := Run{Dir: absolute, RunID: filepath.Base(absolute)}
		manifestPath := filepath.Join(absolute, "manifest.json")
		data, readErr := os.ReadFile(manifestPath)
		switch {
		case readErr == nil:
			var manifest runlog.Manifest
			if jsonErr := json.Unmarshal(data, &manifest); jsonErr != nil {
				warnings = append(warnings, fmt.Sprintf("manifest.json 无法解析（%s）：%v", absolute, jsonErr))
			} else {
				run.Manifest = &manifest
				if strings.TrimSpace(manifest.RunID) != "" {
					run.RunID = manifest.RunID
				}
			}
		case !os.IsNotExist(readErr):
			warnings = append(warnings, fmt.Sprintf("manifest.json 读取失败（%s）：%v", absolute, readErr))
		}
		if previousDir, duplicate := seenRunIDs[run.RunID]; duplicate {
			warnings = append(warnings, fmt.Sprintf(
				"两个 run 共用 run_id %q（%s 和 %s）；按 run 维度折叠时它们会合并，请确认这是预期。",
				run.RunID, previousDir, absolute))
		} else {
			seenRunIDs[run.RunID] = absolute
		}
		runs = append(runs, run)
		return nil
	}

	for _, input := range inputs {
		input = strings.TrimSpace(input)
		if input == "" {
			continue
		}
		info, err := os.Stat(input)
		if err != nil {
			return nil, warnings, fmt.Errorf("stat %s: %w", input, err)
		}
		if !info.IsDir() {
			base := strings.ToLower(filepath.Base(input))
			if base != spansFile && base != deviceFile {
				return nil, warnings, fmt.Errorf(
					"%w: %s: expected a run directory, a runs root, or %s/%s",
					ErrInvalidInput, input, spansFile, deviceFile)
			}
			if err := add(filepath.Dir(filepath.Clean(input))); err != nil {
				return nil, warnings, err
			}
			continue
		}
		if hasEvidence(input) {
			if err := add(input); err != nil {
				return nil, warnings, err
			}
			continue
		}
		entries, err := os.ReadDir(input)
		if err != nil {
			return nil, warnings, fmt.Errorf("read %s: %w", input, err)
		}
		subRuns := 0
		nested := 0
		nestedExample := ""
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			candidate := filepath.Join(input, entry.Name())
			if hasEvidence(candidate) {
				if err := add(candidate); err != nil {
					return nil, warnings, err
				}
				subRuns++
				continue
			}
			// A wrapper directory such as runs/<name>/attach/ is common in this
			// project. Do not silently ignore it: report it so the caller can pass
			// the concrete evidence directory instead of getting a thin profile.
			if hasNestedEvidence(candidate) {
				nested++
				if nestedExample == "" {
					nestedExample = candidate
				}
			}
		}
		if nested > 0 {
			warnings = append(warnings, fmt.Sprintf(
				"%s: %d 个嵌套目录含证据但未被选中（run 按直接子目录发现）；例如 %s，需要时请显式传给 --input。",
				input, nested, nestedExample))
		}
		if subRuns == 0 {
			if nested > 0 {
				return nil, warnings, fmt.Errorf("%w: %s: evidence exists only in nested directories (e.g. %s); pass that directory explicitly",
					ErrInvalidInput, input, nestedExample)
			}
			return nil, warnings, fmt.Errorf("%w: %s: no %s or %s found",
				ErrInvalidInput, input, spansFile, deviceFile)
		}
	}
	if len(runs) == 0 {
		return nil, warnings, ErrNoEvidence
	}
	sort.Slice(runs, func(i, j int) bool {
		if runs[i].RunID != runs[j].RunID {
			return runs[i].RunID < runs[j].RunID
		}
		return runs[i].Dir < runs[j].Dir
	})
	return runs, warnings, nil
}

func hasEvidence(dir string) bool {
	for _, name := range []string{spansFile, deviceFile} {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// hasNestedEvidence reports whether dir's immediate subdirectories contain
// evidence. It is used only to warn about wrapper directories, not to expand the
// run set implicitly.
func hasNestedEvidence(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() && hasEvidence(filepath.Join(dir, entry.Name())) {
			return true
		}
	}
	return false
}

// Build streams every selected evidence file through the view. Memory use is
// bounded by the number of distinct folded paths, not by the number of spans, so
// a multi-hundred-megabyte run and a runs root share one code path.
//
// A partial read (for example a truncated spans.jsonl) returns the profile built
// from the records that were read together with a non-nil error. Callers must
// treat that error as "evidence incomplete" and surface it; they may still show
// the partial profile, clearly labelled.
func Build(runs []Run, view View, opts LoadOptions) (Result, error) {
	if err := view.Validate(); err != nil {
		return Result{}, err
	}
	if len(runs) == 0 {
		return Result{}, ErrNoEvidence
	}
	result := NewResult(view)
	var scanErrors []error
	for _, run := range runs {
		result.Runs = append(result.Runs, run.RunID)
		if opts.Spans {
			if err := loadSpans(&result, run); err != nil {
				scanErrors = append(scanErrors, err)
			}
		}
		if opts.Device {
			if err := loadDevice(&result, run); err != nil {
				scanErrors = append(scanErrors, err)
			}
		}
	}
	if len(scanErrors) > 0 {
		return result, fmt.Errorf("evidence read incomplete: %w", errors.Join(scanErrors...))
	}
	return result, nil
}

func loadSpans(result *Result, run Run) error {
	path := filepath.Join(run.Dir, spansFile)
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("%s: %w", path, err)
	}
	defer file.Close()
	scanErr := runlog.ScanSpans(file, func(span runlog.Span) error {
		op := OpFromSpan(span)
		if op.RunID == "" {
			op.RunID = run.RunID
		}
		result.add(op)
		return nil
	})
	if scanErr != nil {
		return fmt.Errorf("%s: %w", path, scanErr)
	}
	return nil
}

func loadDevice(result *Result, run Run) error {
	path := filepath.Join(run.Dir, deviceFile)
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("%s: %w", path, err)
	}
	defer file.Close()
	scanErr := device.ScanSpans(file, func(span device.Span) error {
		op := OpFromDevice(span)
		if op.RunID == "" {
			op.RunID = run.RunID
		}
		result.add(op)
		return nil
	})
	if scanErr != nil {
		return fmt.Errorf("%s: %w", path, scanErr)
	}
	return nil
}
