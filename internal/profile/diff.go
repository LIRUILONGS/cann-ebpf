package profile

import (
	"fmt"
	"sort"
	"strings"
)

// DiffSchemaV1 is the JSON schema for a cross-run differential profile.
const DiffSchemaV1 = "cann.profile.diff.v1"

// PathDelta is one folded path compared between a baseline (A) and a candidate
// (B) run. Delta is B-A, so a positive delta is a regression.
type PathDelta struct {
	Path      string `json:"path"`
	Baseline  int64  `json:"baseline"`
	Candidate int64  `json:"candidate"`
	Delta     int64  `json:"delta"`
	// DeltaPct is Delta/Baseline as a percentage. It is omitted when Baseline
	// is 0, because "infinite regression" is not a useful number; use
	// OnlyInCandidate instead.
	DeltaPct *float64 `json:"delta_pct,omitempty"`
	// OnlyInBaseline / OnlyInCandidate mark paths that did not exist on the
	// other side at all.
	OnlyInBaseline  bool `json:"only_in_baseline,omitempty"`
	OnlyInCandidate bool `json:"only_in_candidate,omitempty"`
}

// DiffResult is the signed difference between two folded profiles.
type DiffResult struct {
	Schema          string      `json:"schema"`
	View            View        `json:"view"`
	Measure         string      `json:"measure"`
	BaselineRuns    []string    `json:"baseline_runs"`
	CandidateRuns   []string    `json:"candidate_runs"`
	BaselineTotal   int64       `json:"baseline_total"`
	CandidateTotal  int64       `json:"candidate_total"`
	Delta           int64       `json:"delta"`
	DeltaPct        *float64    `json:"delta_pct,omitempty"`
	Paths           []PathDelta `json:"paths"`
	OnlyInBaseline  int         `json:"only_in_baseline"`
	OnlyInCandidate int         `json:"only_in_candidate"`

	Warnings []string `json:"warnings"`
}

// Diff compares two profiles that were built with the same view and measure.
// It never re-reads evidence and never mutates either input.
//
// The result is only meaningful when both sides describe a comparable workload;
// Diff records warnings for the cases it can detect (different views, identical
// run sets) but cannot prove comparability. Callers must surface those warnings.
func Diff(baseline, candidate Result) (DiffResult, error) {
	if err := validateDiffSides(baseline, candidate); err != nil {
		return DiffResult{}, err
	}
	result := DiffResult{
		Schema:         DiffSchemaV1,
		View:           baseline.View,
		Measure:        baseline.Measure,
		BaselineRuns:   append([]string(nil), baseline.Runs...),
		CandidateRuns:  append([]string(nil), candidate.Runs...),
		BaselineTotal:  baseline.Total,
		CandidateTotal: candidate.Total,
		Delta:          candidate.Total - baseline.Total,
		Paths:          []PathDelta{},
		Warnings:       append([]string{}, baseline.Warnings...),
	}
	result.Warnings = append(result.Warnings, candidate.Warnings...)
	if baseline.Total > 0 {
		percent := float64(result.Delta) / float64(baseline.Total) * 100
		result.DeltaPct = &percent
	}
	if sameRunSet(baseline.Runs, candidate.Runs) {
		result.Warnings = append(result.Warnings,
			"baseline 与 candidate 使用同一组 run；这是自比较，delta 应恒为 0，不能当作回归结论。")
	}

	paths := make([]string, 0, len(baseline.Samples)+len(candidate.Samples))
	seen := make(map[string]struct{}, len(baseline.Samples)+len(candidate.Samples))
	for path := range baseline.Samples {
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	for path := range candidate.Samples {
		if _, ok := seen[path]; ok {
			continue
		}
		paths = append(paths, path)
	}

	for _, path := range paths {
		a, inA := baseline.Samples[path]
		b, inB := candidate.Samples[path]
		delta := PathDelta{
			Path:            path,
			Baseline:        a,
			Candidate:       b,
			Delta:           b - a,
			OnlyInBaseline:  inA && !inB,
			OnlyInCandidate: inB && !inA,
		}
		if inA && a > 0 {
			percent := float64(b-a) / float64(a) * 100
			delta.DeltaPct = &percent
		}
		if delta.OnlyInBaseline {
			result.OnlyInBaseline++
		}
		if delta.OnlyInCandidate {
			result.OnlyInCandidate++
		}
		result.Paths = append(result.Paths, delta)
	}
	sort.Slice(result.Paths, func(i, j int) bool {
		left, right := abs64(result.Paths[i].Delta), abs64(result.Paths[j].Delta)
		if left != right {
			return left > right
		}
		return result.Paths[i].Path < result.Paths[j].Path
	})
	return result, nil
}

func validateDiffSides(baseline, candidate Result) error {
	if baseline.Measure != candidate.Measure {
		return fmt.Errorf("measure mismatch: baseline=%q candidate=%q", baseline.Measure, candidate.Measure)
	}
	if strings.Join(baseline.View.Stack, ";") != strings.Join(candidate.View.Stack, ";") {
		return fmt.Errorf("stack mismatch: baseline=%q candidate=%q",
			strings.Join(baseline.View.Stack, ">"), strings.Join(candidate.View.Stack, ">"))
	}
	if strings.TrimSpace(baseline.Measure) == "" {
		return fmt.Errorf("measure is empty")
	}
	return nil
}

func sameRunSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, run := range a {
		counts[run]++
	}
	for _, run := range b {
		counts[run]--
	}
	for _, count := range counts {
		if count != 0 {
			return false
		}
	}
	return true
}

func abs64(value int64) int64 {
	if value < 0 {
		return -value
	}
	return value
}

// TopPaths returns at most n deltas ordered by absolute change. n <= 0 returns
// all of them.
func (r DiffResult) TopPaths(n int) []PathDelta {
	if n > 0 && len(r.Paths) > n {
		return r.Paths[:n]
	}
	return r.Paths
}

// Regressions returns deltas where the candidate grew, ordered by size.
func (r DiffResult) Regressions(n int) []PathDelta {
	return filterDeltas(r.Paths, func(d PathDelta) bool { return d.Delta > 0 }, n)
}

// Improvements returns deltas where the candidate shrank, ordered by size.
func (r DiffResult) Improvements(n int) []PathDelta {
	return filterDeltas(r.Paths, func(d PathDelta) bool { return d.Delta < 0 }, n)
}

func filterDeltas(paths []PathDelta, keep func(PathDelta) bool, limit int) []PathDelta {
	out := make([]PathDelta, 0, len(paths))
	for _, path := range paths {
		if keep(path) {
			out = append(out, path)
		}
	}
	if limit > 0 && len(out) > limit {
		return out[:limit]
	}
	return out
}
