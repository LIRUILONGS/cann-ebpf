package probes

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Kernel tracepoint layout validation.
//
// The BPF programs read tracepoint payloads through hand-written structs, so the
// field offsets are baked into the object file (sched_switch prev_pid@24,
// sys_enter_futex op@24, and so on — all taken from 5.10 aarch64). That is
// correct on the kernel the project was validated against and silently wrong
// anywhere else: a shifted field does not fail the verifier, it just reports
// nonsense.
//
// Full CO-RE is the real fix and is tracked in docs/KNOWN-LIMITS.md. Until then
// this check reads the running kernel's tracefs `format` files and refuses to
// start when an offset differs, which turns "silently wrong data" into a clear,
// actionable error.

// traceFieldRE matches one field line of a tracefs format file:
//
//	field:__u32 prev_pid;	offset:24;	size:4;	signed:0;
var traceFieldRE = regexp.MustCompile(`field:([^;]+);\s*offset:(\d+);`)

// traceArraySuffixRE removes array suffixes such as "[]" or "[6]" from a field
// declaration, so the last identifier is the field name.
var traceArraySuffixRE = regexp.MustCompile(`\[[^\]]*\]`)

// layoutExpectation is one tracepoint the BPF object depends on.
type layoutExpectation struct {
	// tracepoint is the tracefs event path, e.g. "sched/sched_switch".
	tracepoint string
	// fields maps the byte offset the compiled BPF expects to the field names
	// that can carry it. Kernels disagree on names: raw_syscalls/sys_enter uses
	// "id" on 5.10 while other tracepoints use "__syscall_nr", at the same
	// offset, so the check accepts any of them.
	fields map[int][]string
}

// expectedLayouts mirrors the structs in internal/probes/bpf/cann.bpf.c.
// Keep them in sync: if a struct changes, this table must change with it.
var expectedLayouts = []layoutExpectation{
	{
		tracepoint: "sched/sched_switch",
		fields:     map[int][]string{24: {"prev_pid"}, 56: {"next_pid"}},
	},
	{
		tracepoint: "raw_syscalls/sys_enter",
		fields:     map[int][]string{8: {"id", "__syscall_nr"}, 16: {"args"}},
	},
}

// parseTracepointFormat extracts field -> offset from a tracefs format file.
func parseTracepointFormat(text string) map[string]int {
	out := map[string]int{}
	for _, m := range traceFieldRE.FindAllStringSubmatch(text, -1) {
		offset, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		// The field captures its declaration, e.g. "__u32 prev_pid"; the name is
		// the last identifier before any array suffix.
		// Declarations look like "__u32 prev_pid" or, for dynamic strings,
		// "__data_loc char[] prev_comm" — the name is the last identifier after
		// any array suffix is removed.
		decl := traceArraySuffixRE.ReplaceAllString(strings.TrimSpace(m[1]), " ")
		parts := strings.Fields(decl)
		if len(parts) < 2 {
			continue
		}
		name := strings.TrimRight(parts[len(parts)-1], "*")
		out[name] = offset
	}
	return out
}

// layoutMismatches compares the expected offsets with what the kernel reports.
// It returns one human-readable line per mismatch, sorted for stable output.
func layoutMismatches(expected layoutExpectation, actual map[string]int) []string {
	var problems []string
	offsets := make([]int, 0, len(expected.fields))
	for offset := range expected.fields {
		offsets = append(offsets, offset)
	}
	sort.Ints(offsets)
	for _, want := range offsets {
		names := expected.fields[want]
		// Accept the field when any of its known names sits at the expected
		// offset; only when none does is the layout genuinely different.
		matched := ""
		for _, name := range names {
			if got, ok := actual[name]; ok && got == want {
				matched = name
				break
			}
		}
		if matched != "" {
			continue
		}
		// Report the most concrete diagnosis available.
		detail := ""
		for _, name := range names {
			if got, ok := actual[name]; ok {
				detail = fmt.Sprintf("field %q is at offset %d", name, got)
				break
			}
		}
		if detail == "" {
			detail = fmt.Sprintf("none of %v is present", names)
		}
		problems = append(problems, fmt.Sprintf(
			"%s: %s, compiled BPF expects offset %d", expected.tracepoint, detail, want))
	}
	return problems
}
