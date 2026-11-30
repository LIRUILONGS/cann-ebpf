package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"

	"cann-ebpf/internal/analyze"
)

// cmdCompare answers one question: did the change make the submission path
// cheaper? It is deliberately rate-based, because entries from runs of different
// length are not comparable.
func cmdCompare(args []string) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	baseline := fs.String("baseline", "", "baseline run directory (needs probe_stats.json + manifest.json)")
	candidate := fs.String("candidate", "", "candidate run directory")
	baselineMetrics := fs.String("baseline-metrics", "", "optional Prometheus sample dir for the baseline")
	candidateMetrics := fs.String("candidate-metrics", "", "optional Prometheus sample dir for the candidate")
	asJSON := fs.Bool("json", false, "emit JSON instead of a table")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: cann-ebpf compare --baseline <run> --candidate <run> [--baseline-metrics <dir>] [--candidate-metrics <dir>] [--json]")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *baseline == "" || *candidate == "" {
		fs.Usage()
		return 2
	}

	base, err := analyze.LoadSnapshot("baseline", *baseline)
	if err != nil {
		fmt.Fprintf(os.Stderr, "compare: %v\n", err)
		return 4
	}
	cand, err := analyze.LoadSnapshot("candidate", *candidate)
	if err != nil {
		fmt.Fprintf(os.Stderr, "compare: %v\n", err)
		return 4
	}
	if *baselineMetrics != "" {
		if err := base.AttachTokens(*baselineMetrics); err != nil {
			fmt.Fprintf(os.Stderr, "compare: baseline tokens: %v\n", err)
			return 4
		}
	}
	if *candidateMetrics != "" {
		if err := cand.AttachTokens(*candidateMetrics); err != nil {
			fmt.Fprintf(os.Stderr, "compare: candidate tokens: %v\n", err)
			return 4
		}
	}

	rows := analyze.Compare(base, cand)
	if *asJSON {
		payload, err := json.MarshalIndent(struct {
			Baseline  analyze.Snapshot `json:"baseline"`
			Candidate analyze.Snapshot `json:"candidate"`
			Rows      []analyze.Row    `json:"rows"`
		}{base, cand, rows}, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "compare: %v\n", err)
			return 5
		}
		os.Stdout.Write(append(payload, '\n'))
		return 0
	}

	fmt.Fprintf(os.Stderr, "baseline  window=%.1fs launch=%s\n", base.DurationS, base.LaunchFunc)
	fmt.Fprintf(os.Stderr, "candidate window=%.1fs launch=%s\n", cand.DurationS, cand.LaunchFunc)
	out := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(out, "指标\t基线\t候选\t倍率\t方向")
	for _, row := range rows {
		direction := "-"
		if row.Ratio > 1 {
			direction = "上升"
			if row.LowerIsBetter {
				direction = "上升(变差)"
			}
		} else if row.Ratio > 0 && row.Ratio < 1 {
			direction = "下降"
			if !row.LowerIsBetter {
				direction = "下降(变差)"
			}
		}
		fmt.Fprintf(out, "%s\t%s %s\t%s %s\t%sx\t%s\n",
			row.Metric, formatValue(row.Baseline), row.Unit, formatValue(row.Candidate), row.Unit, formatRatio(row.Ratio), direction)
	}
	_ = out.Flush()

	// Per-token ratios divide by the token rate, so two runs at different load
	// are not comparable on those rows even though the rates themselves are.
	if base.HasTokens && cand.HasTokens && base.TokensPerSecond > 0 {
		loadRatio := cand.TokensPerSecond / base.TokensPerSecond
		if loadRatio < 0.8 || loadRatio > 1.25 {
			fmt.Fprintf(os.Stderr,
				"注意：两次 run 的 token 速率相差 %.2fx（%.1f vs %.1f tok/s），"+
					"属于不同负载；per-token 行只反映“单位产出要多少次操作”，不能直接当作配置优劣。\n",
				loadRatio, base.TokensPerSecond, cand.TokensPerSecond)
		}
	}
	return 0
}

// formatValue keeps small rates readable instead of rounding 0.017 to 0.00.
func formatValue(v float64) string {
	switch {
	case v == 0:
		return "0"
	case v < 0.1:
		return fmt.Sprintf("%.4f", v)
	case v < 10:
		return fmt.Sprintf("%.3f", v)
	default:
		return fmt.Sprintf("%.2f", v)
	}
}

func formatRatio(v float64) string {
	switch {
	case v == 0:
		return "-"
	case v < 0.01:
		return "<0.01"
	default:
		return fmt.Sprintf("%.2f", v)
	}
}
