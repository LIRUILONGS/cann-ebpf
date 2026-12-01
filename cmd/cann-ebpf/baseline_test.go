package main

import (
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseBaselineCommandDefaults(t *testing.T) {
	cfg, err := parseBaselineCommand(nil, io.Discard)
	if err != nil {
		t.Fatalf("parseBaselineCommand: %v", err)
	}
	if cfg.Out != "baseline" {
		t.Fatalf("out = %q", cfg.Out)
	}
	if !reflect.DeepEqual(cfg.Formats, []string{"json"}) {
		t.Fatalf("formats = %v", cfg.Formats)
	}
	if cfg.NoRedact || cfg.DMI {
		t.Fatalf("redaction/dmi defaults = no-redact:%v dmi:%v", cfg.NoRedact, cfg.DMI)
	}
	if cfg.ProcRoot != "/proc" || cfg.SysRoot != "/sys" {
		t.Fatalf("roots = %q %q", cfg.ProcRoot, cfg.SysRoot)
	}
	if cfg.Timeout != 5*time.Second {
		t.Fatalf("timeout = %s", cfg.Timeout)
	}
}

func TestParseBaselineCommandFlags(t *testing.T) {
	cfg, err := parseBaselineCommand([]string{
		"--out", "runs/host-a",
		"--format", "html,md,json",
		"--no-redact",
		"--dmi",
		"--proc-root", "/tmp/proc",
		"--sys-root", "/tmp/sys",
		"--timeout", "2s",
	}, io.Discard)
	if err != nil {
		t.Fatalf("parseBaselineCommand: %v", err)
	}
	if cfg.Out != "runs/host-a" {
		t.Fatalf("out = %q", cfg.Out)
	}
	if !reflect.DeepEqual(cfg.Formats, []string{"html", "md", "json"}) {
		t.Fatalf("formats = %v", cfg.Formats)
	}
	if !cfg.NoRedact || !cfg.DMI {
		t.Fatalf("flags = no-redact:%v dmi:%v", cfg.NoRedact, cfg.DMI)
	}
	if cfg.ProcRoot != "/tmp/proc" || cfg.SysRoot != "/tmp/sys" || cfg.Timeout != 2*time.Second {
		t.Fatalf("roots/timeout = %q %q %s", cfg.ProcRoot, cfg.SysRoot, cfg.Timeout)
	}
}

func TestParseBaselineFormats(t *testing.T) {
	cases := []struct {
		spec string
		want []string
	}{
		{"json", []string{"json"}},
		{"json,md,html", []string{"json", "md", "html"}},
		{" JSON , md ", []string{"json", "md"}},
		{"json,,json", []string{"json"}},
		{"md,html,md", []string{"md", "html"}},
	}
	for _, tc := range cases {
		got, err := parseBaselineFormats(tc.spec)
		if err != nil {
			t.Fatalf("parseBaselineFormats(%q): %v", tc.spec, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("parseBaselineFormats(%q) = %v, want %v", tc.spec, got, tc.want)
		}
	}

	for _, spec := range []string{"", " ", ",", "pdf", "json,pdf"} {
		if _, err := parseBaselineFormats(spec); err == nil {
			t.Fatalf("parseBaselineFormats(%q) succeeded, want error", spec)
		}
	}
}

func TestParseBaselineFormatsHaveRenderers(t *testing.T) {
	// Every accepted format must have a renderer, otherwise cmdBaseline would
	// write nothing for a format that passed validation.
	formats, err := parseBaselineFormats("json,md,html")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range formats {
		if baselineRenderers[name] == nil {
			t.Fatalf("format %q has no renderer", name)
		}
	}
}

func TestBaselineOutputPath(t *testing.T) {
	cases := []struct{ base, format, want string }{
		{"baseline", "json", "baseline.json"},
		{"baseline", "md", "baseline.md"},
		{"baseline", "html", "baseline.html"},
		{"runs/host-a", "json", "runs/host-a.json"},
		{`C:\tmp\host-a`, "md", `C:\tmp\host-a.md`},
	}
	for _, tc := range cases {
		if got := baselineOutputPath(tc.base, tc.format); got != tc.want {
			t.Fatalf("baselineOutputPath(%q, %q) = %q, want %q", tc.base, tc.format, got, tc.want)
		}
	}
}

func TestBaselineSummary(t *testing.T) {
	cases := []struct {
		paths       []string
		cards       int
		unavailable int
		bytes       int
		redacted    bool
		want        string
	}{
		{
			paths:       []string{"baseline.json"},
			cards:       8,
			unavailable: 2,
			bytes:       15234,
			redacted:    true,
			want:        "baseline out=baseline.json cards=8 unavailable=2 redacted=true bytes=15234",
		},
		{
			paths:       []string{"baseline.json", "baseline.md", "baseline.html"},
			cards:       0,
			unavailable: 0,
			bytes:       4096,
			redacted:    false,
			want:        "baseline out=baseline.json,baseline.md,baseline.html cards=0 unavailable=0 redacted=false bytes=4096",
		},
		{
			paths:       nil,
			cards:       0,
			unavailable: 6,
			bytes:       0,
			redacted:    true,
			want:        "baseline out=<none> cards=0 unavailable=6 redacted=true bytes=0",
		},
	}
	for _, tc := range cases {
		got := baselineSummary(tc.paths, tc.cards, tc.unavailable, tc.bytes, tc.redacted)
		if got != tc.want {
			t.Fatalf("baselineSummary = %q, want %q", got, tc.want)
		}
		if strings.Contains(got, "\n") {
			t.Fatalf("summary must be one line: %q", got)
		}
	}
}

func TestParseBaselineCommandRejectsBadFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"empty out", []string{"--out", " "}},
		{"empty proc root", []string{"--proc-root", ""}},
		{"empty sys root", []string{"--sys-root", ""}},
		{"zero timeout", []string{"--timeout", "0s"}},
		{"negative timeout", []string{"--timeout", "-1s"}},
		{"bad format", []string{"--format", "yaml"}},
		{"positional", []string{"extra"}},
	}
	for _, tc := range cases {
		if _, err := parseBaselineCommand(tc.args, io.Discard); err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
	}
}

func TestParseBaselineCommandHelpAndUnknownFlag(t *testing.T) {
	if _, err := parseBaselineCommand([]string{"--help"}, io.Discard); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("--help error = %v, want flag.ErrHelp", err)
	}
	_, err := parseBaselineCommand([]string{"--bogus"}, io.Discard)
	if !errors.Is(err, errBaselineFlagParse) {
		t.Fatalf("unknown flag error = %v, want errBaselineFlagParse", err)
	}
}
