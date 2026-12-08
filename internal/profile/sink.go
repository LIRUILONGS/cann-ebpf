package profile

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
)

// WriteFolded writes the classic folded-stack text format used by flame-graph
// renderers: "<path> <value>" one line per folded path, ordered by value.
func WriteFolded(w io.Writer, result Result) error {
	for _, path := range result.SortedPaths() {
		if _, err := fmt.Fprintf(w, "%s %d\n", path.Path, path.Value); err != nil {
			return err
		}
	}
	return nil
}

// WriteJSON writes the profile summary as one JSON document. It is the machine
// readable counterpart of WriteText and never contains raw payload data.
func WriteJSON(w io.Writer, result Result) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(struct {
		Schema string `json:"schema"`
		Result
		GeneratedAt string `json:"generated_at"`
	}{
		Schema:      SchemaV1,
		Result:      result,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
	})
}

// WriteText writes a human-readable summary with exclusive and inclusive
// rankings using the default row limit. Exclusive (leaf) time is the headline
// because inclusive time double-counts nested frames.
func WriteText(w io.Writer, result Result) error {
	return WriteTextTop(w, result, 15)
}

// WriteTextTop is WriteText with an explicit row limit per ranking. n <= 0
// keeps every folded path.
func WriteTextTop(w io.Writer, result Result, n int) error {
	if _, err := fmt.Fprintf(w, "profile view=%s measure=%s unit=%s\n",
		ViewName(result.View), result.Measure, Unit(result.Measure)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "stack=%s\n", strings.Join(result.View.Stack, " > ")); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "runs=%d ops=%d measured=%d filtered=%d not_applicable=%d unmeasured=%d below_min=%d\n",
		len(result.Runs), result.Ops, result.Measured, result.Filtered,
		result.NotApplicable, result.Unmeasured, result.BelowMin); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "total=%d %s folded_paths=%d\n",
		result.Total, Unit(result.Measure), len(result.Samples)); err != nil {
		return err
	}
	if len(result.Warnings) > 0 {
		if _, err := fmt.Fprintln(w, "warnings:"); err != nil {
			return err
		}
		for _, warning := range result.Warnings {
			if _, err := fmt.Fprintf(w, "  - %s\n", warning); err != nil {
				return err
			}
		}
	}

	leaves := result.TopLeaves(n)
	if len(leaves) > 0 {
		if _, err := fmt.Fprintln(w, "\nexclusive (leaf) frames:"); err != nil {
			return err
		}
		table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "  VALUE\tPERCENT\tFRAME")
		for _, leaf := range leaves {
			fmt.Fprintf(table, "  %d\t%.2f%%\t%s\n", leaf.Value, percent(leaf.Value, result.Total), leaf.Frame)
		}
		if err := table.Flush(); err != nil {
			return err
		}
	}

	paths := result.TopPaths(n)
	if len(paths) > 0 {
		if _, err := fmt.Fprintln(w, "\ninclusive folded paths:"); err != nil {
			return err
		}
		table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(table, "  VALUE\tPERCENT\tPATH")
		for _, path := range paths {
			fmt.Fprintf(table, "  %d\t%.2f%%\t%s\n", path.Value, percent(path.Value, result.Total), path.Path)
		}
		if err := table.Flush(); err != nil {
			return err
		}
	}

	if result.Measure == MeasureCount && len(result.Runs) > 1 {
		if _, err := fmt.Fprintln(w, "\nnote: measure=count 是操作数口径；跨 run 比较耗时请用 measure=wall/offcpu/device。"); err != nil {
			return err
		}
	}
	return nil
}

// Completeness is the share of applicable operations whose value was actually
// sampled. It answers "how much of this profile rests on measured data".
//
// Operations dropped by --min-value were measured but deliberately excluded from
// the folded total by the caller's threshold. They still count as measured here,
// so raising the threshold cannot make the evidence look less complete.
func Completeness(result Result) float64 {
	measured := result.Measured + result.BelowMin
	denominator := measured + result.Unmeasured + result.NotApplicable
	if denominator <= 0 {
		return 0
	}
	return float64(measured) / float64(denominator)
}

// ViewName returns a display name for a view: the preset name when set,
// otherwise the stack dimensions joined with "-".
func ViewName(view View) string {
	if strings.TrimSpace(view.Name) != "" {
		return view.Name
	}
	return strings.Join(view.Stack, "-")
}

func percent(value, total int64) float64 {
	if total <= 0 {
		return 0
	}
	return float64(value) / float64(total) * 100
}
