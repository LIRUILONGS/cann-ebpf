package probes

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Tracepoint field offsets come from the running kernel, not from the source.
//
// The BPF programs used to declare struct sched_switch_ctx / sched_exit_ctx /
// futex_enter_ctx with layouts copied from 5.10 aarch64. That is correct on one
// kernel and silently wrong everywhere else: the probes still load, the fields
// move, and the report shows plausible nonsense. Now the loader parses
// tracefs `events/<tp>/format` and pushes the offsets into a BPF map, so the
// programs read `ctx + offset` with values that always match the running kernel.
//
// This is the pragmatic half of CO-RE for raw tracepoints (whose payload structs
// are not guaranteed to be in vmlinux BTF). A full BTF/CO-RE port is still the
// long-term plan; see docs/KNOWN-LIMITS.md.

// traceFieldRE matches one field line of a tracefs format file:
//
//	field:__u32 prev_pid;	offset:24;	size:4;	signed:0;
var traceFieldRE = regexp.MustCompile(`field:([^;]+);\s*offset:(\d+);`)

// traceArraySuffixRE strips array suffixes ("[]" or "[6]") from a declaration so
// the last identifier is the field name.
var traceArraySuffixRE = regexp.MustCompile(`\[[^\]]*\]`)

// parseTracepointFormat extracts field -> offset from a tracefs format file.
func parseTracepointFormat(text string) map[string]int {
	out := map[string]int{}
	for _, m := range traceFieldRE.FindAllStringSubmatch(text, -1) {
		offset, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		decl := traceArraySuffixRE.ReplaceAllString(strings.TrimSpace(m[1]), " ")
		parts := strings.Fields(decl)
		if len(parts) < 2 {
			continue
		}
		name := strings.TrimRight(parts[len(parts)-1], "*")
		// common_* fields are shared by every tracepoint and carry no meaning
		// here; keep them out so a lookup cannot accidentally match one.
		if strings.HasPrefix(name, "common_") {
			continue
		}
		out[name] = offset
	}
	return out
}

// tracepointOffsets is the exact value written into the BPF tp_offsets_map. The
// field order and types must match struct tp_offsets in cann.bpf.c.
type tracepointOffsets struct {
	SchedPrevPID uint32
	SchedNextPID uint32
	SchedExitPID uint32
	FutexOp      uint32
}

// offsetRequirement is one field the BPF object needs at run time.
type offsetRequirement struct {
	tracepoint string
	field      string
	// alternates are other names for the same field on other kernels.
	alternates []string
	// assign copies the resolved offset into the offsets struct.
	assign func(o *tracepointOffsets, off uint32)
}

// offsetRequirements is the single list of tracepoint fields the programs read.
// Keeping it here means the C side has no layout knowledge at all.
var offsetRequirements = []offsetRequirement{
	{tracepoint: "sched/sched_switch", field: "prev_pid", assign: func(o *tracepointOffsets, v uint32) { o.SchedPrevPID = v }},
	{tracepoint: "sched/sched_switch", field: "next_pid", assign: func(o *tracepointOffsets, v uint32) { o.SchedNextPID = v }},
	{tracepoint: "sched/sched_process_exit", field: "pid", assign: func(o *tracepointOffsets, v uint32) { o.SchedExitPID = v }},
	{tracepoint: "syscalls/sys_enter_futex", field: "op", assign: func(o *tracepointOffsets, v uint32) { o.FutexOp = v }},
}

// resolveOffsets fills the offsets struct from a map of parsed formats. It
// returns one problem per unresolved field, so the caller can report all of them
// at once instead of failing on the first.
func resolveOffsets(formats map[string]map[string]int) (tracepointOffsets, []string) {
	var out tracepointOffsets
	var problems []string
	for _, req := range offsetRequirements {
		fields, ok := formats[req.tracepoint]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: format not readable", req.tracepoint))
			continue
		}
		found := false
		for _, name := range append([]string{req.field}, req.alternates...) {
			if offset, ok := fields[name]; ok {
				req.assign(&out, uint32(offset))
				found = true
				break
			}
		}
		if !found {
			problems = append(problems, fmt.Sprintf("%s: field %q not found", req.tracepoint, req.field))
		}
	}
	sort.Strings(problems)
	return out, problems
}
