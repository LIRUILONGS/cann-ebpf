package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cann-ebpf/internal/report"
)

// cmdChapters writes one report per observation category plus an index.
//
// It is a thin front-end to the report pipeline: the split behaviour already
// exists behind `report --split`, but handing someone "run chapters" is easier
// than remembering the flag, and the defaults here are the ones a chapter export
// wants (markdown + html, index, nothing else).
func cmdChapters(args []string) int {
	fs := flag.NewFlagSet("chapters", flag.ContinueOnError)
	input := fs.String("input", "", "run directory or spans.jsonl path")
	metricsPath := fs.String("metrics", "", "metrics.jsonl path or metrics run directory (optional)")
	stacksPath := fs.String("stacks", "", "stacks run directory or stacks.folded path (optional)")
	outDir := fs.String("out", "", "output directory (default <input>/chapters)")
	format := fs.String("format", "html,md", "output formats per chapter: html, md, pdf or a combination")
	images := fs.Bool("images", false, "also render a PNG per chapter (needs a browser)")
	browser := fs.String("browser", "", "browser executable for --images (default: auto-detect)")
	groups := fs.String("groups", "", "limit to these categories (comma separated; default all)")
	title := fs.String("title", "", "report title")
	slow := fs.Duration("slow-threshold", time.Millisecond, "slow span threshold used by the CDF, heatmap and evidence counters")
	minDuration := fs.Duration("min-duration", 50*time.Microsecond, "minimum span duration shown on the timeline")
	topN := fs.Int("top", report.DefaultTopN, "maximum number of functions in the TopN chart")
	maxSeries := fs.Int("max-series", 1024, "maximum number of metric series embedded per chapter")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: cann-ebpf chapters --input <run> [--metrics M] [--stacks S] [--out DIR] [--format html,md] [--groups a,b] [--images]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*input) == "" && strings.TrimSpace(*metricsPath) == "" && strings.TrimSpace(*stacksPath) == "" {
		fmt.Fprintln(os.Stderr, "chapters: --input, --metrics, and/or --stacks is required")
		return 2
	}

	if strings.TrimSpace(*outDir) == "" {
		base := *input
		if strings.TrimSpace(base) == "" {
			base = *metricsPath
		}
		dir := filepath.Dir(base)
		if dir == "." || strings.TrimSpace(base) == "" {
			dir = "chapters"
		} else {
			dir = filepath.Join(base, "chapters")
		}
		*outDir = dir
	}

	// Delegate to the report pipeline so both entry points cannot drift.
	reportArgs := []string{
		"--split", *outDir,
		"--format", *format,
		"--max-series", fmt.Sprint(*maxSeries),
		"--top", fmt.Sprint(*topN),
		"--slow-threshold", slow.String(),
		"--min-duration", minDuration.String(),
	}
	if strings.TrimSpace(*input) != "" {
		reportArgs = append(reportArgs, "--input", *input)
	}
	if strings.TrimSpace(*metricsPath) != "" {
		reportArgs = append(reportArgs, "--metrics", *metricsPath)
	}
	if strings.TrimSpace(*stacksPath) != "" {
		reportArgs = append(reportArgs, "--stacks", *stacksPath)
	}
	if strings.TrimSpace(*groups) != "" {
		reportArgs = append(reportArgs, "--groups", *groups)
	}
	if strings.TrimSpace(*title) != "" {
		reportArgs = append(reportArgs, "--title", *title)
	}
	if *images {
		reportArgs = append(reportArgs, "--images")
		if strings.TrimSpace(*browser) != "" {
			reportArgs = append(reportArgs, "--browser", *browser)
		}
	}
	return cmdReport(reportArgs)
}
