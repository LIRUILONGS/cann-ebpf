package probes

import (
	"strings"
	"testing"
)

// A synthetic tracefs format file, trimmed to the lines the parser cares about.
const schedSwitchFormat510 = `
name: sched_switch
ID: 322
format:
	field:unsigned short common_type;	offset:0;	size:2;	signed:0;
	field:unsigned char common_flags;	offset:2;	size:1;	signed:0;
	field:__data_loc char[] prev_comm;	offset:8;	size:4;	signed:1;
	field:pid_t prev_pid;	offset:24;	size:4;	signed:1;
	field:int prev_prio;	offset:28;	size:4;	signed:1;
	field:long prev_state;	offset:32;	size:8;	signed:1;
	field:__data_loc char[] next_comm;	offset:40;	size:4;	signed:1;
	field:pid_t next_pid;	offset:56;	size:4;	signed:1;
	field:int next_prio;	offset:60;	size:4;	signed:1;
`

func TestParseTracepointFormat(t *testing.T) {
	fields := parseTracepointFormat(schedSwitchFormat510)
	want := map[string]int{"prev_pid": 24, "next_pid": 56, "prev_prio": 28, "next_prio": 60}
	for name, offset := range want {
		if got, ok := fields[name]; !ok || got != offset {
			t.Errorf("field %s: got %d (present=%v), want %d", name, got, ok, offset)
		}
	}
	if _, ok := fields["prev_comm"]; !ok {
		t.Error("dynamic-array field prev_comm should still be parsed")
	}
}

func TestLayoutMismatchDetected(t *testing.T) {
	expected := layoutExpectation{
		tracepoint: "sched/sched_switch",
		fields:     map[int][]string{24: {"prev_pid"}, 56: {"next_pid"}},
	}

	if problems := layoutMismatches(expected, parseTracepointFormat(schedSwitchFormat510)); len(problems) != 0 {
		t.Fatalf("5.10 layout must match, got %v", problems)
	}

	// 6.x moved the fields; the check must say so instead of passing silently.
	moved := strings.Replace(schedSwitchFormat510, "offset:24;", "offset:32;", 1)
	problems := layoutMismatches(expected, parseTracepointFormat(moved))
	if len(problems) != 1 || !strings.Contains(problems[0], "prev_pid") {
		t.Fatalf("a shifted field must be reported, got %v", problems)
	}
	if !strings.Contains(problems[0], "at offset 32") || !strings.Contains(problems[0], "expects offset 24") {
		t.Errorf("message should carry both offsets: %q", problems[0])
	}
}

func TestLayoutMissingFieldDetected(t *testing.T) {
	expected := layoutExpectation{
		tracepoint: "raw_syscalls/sys_enter",
		fields:     map[int][]string{8: {"id", "__syscall_nr"}, 16: {"args"}},
	}
	// 5.10 calls the syscall number "id"; both names must satisfy the check.
	if problems := layoutMismatches(expected, map[string]int{"id": 8, "args": 16}); len(problems) != 0 {
		t.Fatalf("id@8 must be accepted as __syscall_nr@8: %v", problems)
	}
	problems := layoutMismatches(expected, map[string]int{"id": 8})
	if len(problems) != 1 || !strings.Contains(problems[0], "args") {
		t.Fatalf("missing field must be reported, got %v", problems)
	}
}
