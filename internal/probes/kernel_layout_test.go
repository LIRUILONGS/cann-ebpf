package probes

import (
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

func TestResolveOffsetsFromRealFormats(t *testing.T) {
	// Field names and offsets copied from a 5.10 openEuler kernel.
	formats := map[string]map[string]int{
		"sched/sched_switch":       {"prev_pid": 24, "next_pid": 56},
		"sched/sched_process_exit": {"pid": 24},
		"syscalls/sys_enter_futex": {"op": 24},
	}
	offsets, problems := resolveOffsets(formats)
	if len(problems) != 0 {
		t.Fatalf("5.10 formats must resolve, got %v", problems)
	}
	if offsets.SchedPrevPID != 24 || offsets.SchedNextPID != 56 ||
		offsets.SchedExitPID != 24 || offsets.FutexOp != 24 {
		t.Fatalf("offsets = %+v", offsets)
	}

	// A kernel that renamed or moved a field must be reported, not guessed.
	moved := map[string]map[string]int{
		"sched/sched_switch":       {"prev_pid": 32, "next_pid": 56},
		"sched/sched_process_exit": {"pid": 24},
		"syscalls/sys_enter_futex": {"op": 24},
	}
	offsets, problems = resolveOffsets(moved)
	if len(problems) != 0 {
		t.Fatalf("moved offsets are still resolvable (that is the point), got %v", problems)
	}
	if offsets.SchedPrevPID != 32 {
		t.Errorf("offset should come from the kernel, got %d", offsets.SchedPrevPID)
	}

	missing := map[string]map[string]int{
		"sched/sched_switch": {"prev_pid": 24},
	}
	_, problems = resolveOffsets(missing)
	if len(problems) < 3 {
		t.Fatalf("missing tracepoints/fields must all be reported, got %v", problems)
	}
}
