package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"cann-ebpf/internal/baseline"
)

// Exit codes follow report.go: 2 for bad flags, 3 for a failed collection and
// 4 for a failed write.
const (
	baselineExitOK      = 0
	baselineExitUsage   = 2
	baselineExitCollect = 3
	baselineExitWrite   = 4
)

// errBaselineFlagParse marks an error that the flag package already reported on
// its own output stream, so cmdBaseline does not echo it a second time.
var errBaselineFlagParse = errors.New("flag parse")

// baselineRenderers maps a --format name to the renderer that produces it.
// Renderers are pure functions of the document, so every format is rendered
// from the same collection pass and the JSON stays the authoritative record.
var baselineRenderers = map[string]func(*baseline.Baseline) ([]byte, error){
	"json": baseline.RenderJSON,
	"md":   baseline.RenderMarkdown,
	"html": baseline.RenderHTML,
}

// baselineConfig is the parsed command line. It is a plain struct so tests can
// assert flag parsing, format validation and output-path derivation without
// collecting from the live machine.
type baselineConfig struct {
	Out      string
	Formats  []string
	NoRedact bool
	DMI      bool
	ProcRoot string
	SysRoot  string
	Timeout  time.Duration
}

// parseBaselineCommand parses the baseline flag set. It returns a config or an
// error suitable for printing as "baseline: <err>".
func parseBaselineCommand(args []string, stderr io.Writer) (baselineConfig, error) {
	fs := flag.NewFlagSet("baseline", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "baseline", "output path base; writes <out>.<format>")
	format := fs.String("format", "json", "comma-separated output formats: json,md,html")
	noRedact := fs.Bool("no-redact", false, "emit raw serial numbers and MACs (default is redacted)")
	dmi := fs.Bool("dmi", false, "allow dmidecode for DIMM details (needs root; failure only degrades)")
	procRoot := fs.String("proc-root", "/proc", "procfs root override")
	sysRoot := fs.String("sys-root", "/sys", "sysfs root override")
	timeout := fs.Duration("timeout", 5*time.Second, "per-command timeout")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return baselineConfig{}, err
		}
		return baselineConfig{}, fmt.Errorf("%w: %v", errBaselineFlagParse, err)
	}
	if fs.NArg() > 0 {
		return baselineConfig{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(*out) == "" {
		return baselineConfig{}, errors.New("--out must not be empty")
	}
	if strings.TrimSpace(*procRoot) == "" {
		return baselineConfig{}, errors.New("--proc-root must not be empty")
	}
	if strings.TrimSpace(*sysRoot) == "" {
		return baselineConfig{}, errors.New("--sys-root must not be empty")
	}
	if *timeout <= 0 {
		return baselineConfig{}, errors.New("--timeout must be positive")
	}
	formats, err := parseBaselineFormats(*format)
	if err != nil {
		return baselineConfig{}, err
	}
	return baselineConfig{
		Out:      *out,
		Formats:  formats,
		NoRedact: *noRedact,
		DMI:      *dmi,
		ProcRoot: *procRoot,
		SysRoot:  *sysRoot,
		Timeout:  *timeout,
	}, nil
}

// parseBaselineFormats normalises a comma list such as "json,md,html". Empty
// items are ignored and duplicates collapse to their first occurrence, so
// --format json,json still writes one file.
func parseBaselineFormats(spec string) ([]string, error) {
	var formats []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(spec, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			continue
		}
		if _, ok := baselineRenderers[name]; !ok {
			return nil, fmt.Errorf("unknown format %q (want json, md or html)", part)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		formats = append(formats, name)
	}
	if len(formats) == 0 {
		return nil, errors.New("--format must list at least one of json, md, html")
	}
	return formats, nil
}

// baselineOutputPath derives one output file from the --out base. The base is
// used verbatim and only the format suffix is appended, so "runs/host-a" with
// --format json,md writes runs/host-a.json and runs/host-a.md.
func baselineOutputPath(base, format string) string {
	return base + "." + format
}

// baselineSummary renders the single result line printed on success, for
// example:
//
//	baseline out=baseline.json cards=8 unavailable=2 redacted=true bytes=15234
//
// paths lists only the files that were actually written; cards is the number of
// NPU dies found, unavailable the number of recorded unavailable entries and
// bytes the total size of the written files.
func baselineSummary(paths []string, cards, unavailable, bytes int, redacted bool) string {
	out := "<none>"
	if len(paths) > 0 {
		out = strings.Join(paths, ",")
	}
	return fmt.Sprintf("baseline out=%s cards=%d unavailable=%d redacted=%t bytes=%d",
		out, cards, unavailable, redacted, bytes)
}

// cmdBaseline writes a static inventory of this machine. It never attaches
// probes and never runs non-read-only commands: it answers "what is this
// machine", while report answers "what happened during this run".
func cmdBaseline(args []string) int {
	cfg, err := parseBaselineCommand(args, os.Stderr)
	if err != nil {
		// --help is a successful request, matching cmdStacks.
		if errors.Is(err, flag.ErrHelp) {
			return baselineExitOK
		}
		// The flag package already printed its own diagnostic.
		if !errors.Is(err, errBaselineFlagParse) {
			fmt.Fprintf(os.Stderr, "baseline: %v\n", err)
		}
		return baselineExitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	b, err := baseline.Collect(ctx, baseline.Options{
		ProcRoot:    cfg.ProcRoot,
		SysRoot:     cfg.SysRoot,
		NoRedact:    cfg.NoRedact,
		IncludeDMI:  cfg.DMI,
		Run:         baseline.NewExecRunner(),
		Timeout:     cfg.Timeout,
		ToolVersion: toolVersion,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "baseline: collect: %v\n", err)
		return baselineExitCollect
	}

	var written []string
	totalBytes := 0
	failed := 0
	for _, name := range cfg.Formats {
		path := baselineOutputPath(cfg.Out, name)
		data, renderErr := baselineRenderers[name](b)
		if renderErr != nil {
			fmt.Fprintf(os.Stderr, "baseline: render %s: %v\n", name, renderErr)
			failed++
			continue
		}
		if writeErr := os.WriteFile(path, data, 0o644); writeErr != nil {
			fmt.Fprintf(os.Stderr, "baseline: write %s %s: %v\n", name, path, writeErr)
			failed++
			continue
		}
		written = append(written, path)
		totalBytes += len(data)
	}

	cards := len(b.NPU.Cards)
	fmt.Println(baselineSummary(written, cards, len(b.Unavailable), totalBytes, !cfg.NoRedact))
	if failed > 0 {
		return baselineExitWrite
	}
	return baselineExitOK
}
