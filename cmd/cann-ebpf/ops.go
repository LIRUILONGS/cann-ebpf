package main

import (
	"flag"
	"fmt"
	"os"

	"cann-ebpf/internal/ops"
)

// cmdOps implements `cann-ebpf ops`: an offline parser for msprof op-level
// Chrome Trace output. It never touches the target process or any service.
func cmdOps(args []string) int {
	fs := flag.NewFlagSet("ops", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "machine-readable JSON output")
	htmlOut := fs.String("html", "", "write a self-contained HTML report (inline SVG charts) to this path")
	durUnit := fs.String("dur-unit", "ns", "unit of the trace dur field: ns, us or ms (msprof task durations are us)")
	tokens := fs.Int64("tokens", 0, "tokens generated in the trace window; enables per-token columns")
	top := fs.Int("top", 0, "show only the top N name/thread rows (0 = all)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: cann-ebpf ops [--json] [--tokens N] [--top N] [--dur-unit ns|us|ms] [--html out.html] <msprof_*.json | run-dir>")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	if *tokens < 0 {
		fmt.Fprintln(os.Stderr, "ops: --tokens must be >= 0")
		return 2
	}

	if err := ops.SetDurUnit(*durUnit); err != nil {
		fmt.Fprintf(os.Stderr, "ops: %v\n", err)
		return 2
	}
	result, err := ops.ParsePathResult(fs.Arg(0), *tokens)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ops: %v\n", err)
		return 1
	}
	result.Limit(*top)

	if *htmlOut != "" {
		if err := os.WriteFile(*htmlOut, []byte(result.HTML()), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "ops: write html: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "ops: html written to %s\n", *htmlOut)
	}

	if *jsonOut {
		writeJSON(result)
		return 0
	}
	ops.WriteText(os.Stdout, result)
	return 0
}
