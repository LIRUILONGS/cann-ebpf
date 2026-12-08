package profile

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
)

// WriteDiffText writes a human-readable differential profile: overall totals
// first, then the largest regressions and improvements with the default limit.
func WriteDiffText(w io.Writer, diff DiffResult) error {
	return WriteDiffTextTop(w, diff, 15)
}

// WriteDiffTextTop is WriteDiffText with an explicit row limit per section.
func WriteDiffTextTop(w io.Writer, diff DiffResult, n int) error {
	if _, err := fmt.Fprintf(w, "profile diff view=%s measure=%s unit=%s\n",
		ViewName(diff.View), diff.Measure, Unit(diff.Measure)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "stack=%s\n", joinStack(diff.View.Stack)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "baseline_runs=%s\n", joinRuns(diff.BaselineRuns)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "candidate_runs=%s\n", joinRuns(diff.CandidateRuns)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "baseline_total=%d candidate_total=%d delta=%d",
		diff.BaselineTotal, diff.CandidateTotal, diff.Delta); err != nil {
		return err
	}
	if diff.DeltaPct != nil {
		if _, err := fmt.Fprintf(w, " (%+.2f%%)", *diff.DeltaPct); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "paths_only_in_baseline=%d paths_only_in_candidate=%d\n",
		diff.OnlyInBaseline, diff.OnlyInCandidate); err != nil {
		return err
	}
	for _, warning := range diff.Warnings {
		if _, err := fmt.Fprintf(w, "warn: %s\n", warning); err != nil {
			return err
		}
	}

	if err := writeDeltaTable(w, "regressions (candidate > baseline)", diff.Regressions(n)); err != nil {
		return err
	}
	return writeDeltaTable(w, "improvements (candidate < baseline)", diff.Improvements(n))
}

func writeDeltaTable(w io.Writer, title string, paths []PathDelta) error {
	if len(paths) == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(w, "\n%s:\n", title); err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "  BASELINE\tCANDIDATE\tDELTA\tDELTA%\tPATH")
	for _, path := range paths {
		percent := "n/a"
		if path.DeltaPct != nil {
			percent = fmt.Sprintf("%+.2f%%", *path.DeltaPct)
		}
		fmt.Fprintf(table, "  %d\t%d\t%+d\t%s\t%s\n",
			path.Baseline, path.Candidate, path.Delta, percent, path.Path)
	}
	return table.Flush()
}

// WriteDiffJSON writes the differential profile as one JSON document.
func WriteDiffJSON(w io.Writer, diff DiffResult) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(diff)
}

func joinStack(stack []string) string {
	out := ""
	for i, dimension := range stack {
		if i > 0 {
			out += " > "
		}
		out += dimension
	}
	return out
}

func joinRuns(runs []string) string {
	if len(runs) == 0 {
		return "(none)"
	}
	out := runs[0]
	for _, run := range runs[1:] {
		out += "," + run
	}
	return out
}
