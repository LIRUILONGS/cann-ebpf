package probes

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unsafe"

	"cann-ebpf/internal/config"
	"cann-ebpf/internal/runlog"

	"github.com/cilium/ebpf"
)

func TestEmbeddedBPFObject(t *testing.T) {
	spec, err := loadCollectionSpec()
	if err != nil {
		t.Fatalf("loadCollectionSpec: %v", err)
	}
	for _, name := range []string{"events", "inflight", "probe_cfg", "probe_stats", "blocking_cfg", "tid_state", "target_pids"} {
		if spec.Maps[name] == nil {
			t.Errorf("map %q missing", name)
		}
	}
	if spec.Maps["probe_stats"] != nil && spec.Maps["probe_stats"].MaxEntries != bpfFunctionSlots {
		t.Fatalf("probe_stats max_entries = %d, want %d", spec.Maps["probe_stats"].MaxEntries, bpfFunctionSlots)
	}
	// probe_cfg gained count_only; the Go struct must stay byte-compatible with
	// struct probe_cfg in cann.bpf.c or Map.Update silently writes garbage.
	if cfg := spec.Maps["probe_cfg"]; cfg != nil {
		if cfg.ValueSize != uint32(unsafe.Sizeof(probeConfig{})) {
			t.Fatalf("probe_cfg value_size = %d, Go probeConfig = %d", cfg.ValueSize, unsafe.Sizeof(probeConfig{}))
		}
	}
	if got, want := len(spec.Programs), 2*len(supportedFunctions)+len(blockingPrograms); got != want {
		t.Fatalf("programs = %d, want %d", got, want)
	}
	for _, fn := range supportedFunctions {
		entry, exit := programNames(fn)
		if spec.Programs[entry] == nil {
			t.Errorf("entry program %q missing", entry)
		}
		if spec.Programs[exit] == nil {
			t.Errorf("exit program %q missing", exit)
		}
	}
	for _, bp := range blockingPrograms {
		program := spec.Programs[bp.name]
		if program == nil {
			t.Errorf("blocking program %q missing", bp.name)
			continue
		}
		wantType := ebpf.TracePoint
		if bp.kind != "tracepoint" {
			wantType = ebpf.Kprobe
		}
		if program.Type != wantType {
			t.Errorf("blocking program %q type = %v, want %v", bp.name, program.Type, wantType)
		}
	}
}

func TestResolveHardwareMode(t *testing.T) {
	enabled := &config.Document{Spec: config.Spec{Hardware: config.Hardware{Enabled: true, IntervalS: 5}}}
	disabled := &config.Document{Spec: config.Spec{Hardware: config.Hardware{Enabled: "off"}}}
	cases := []struct {
		profile *config.Document
		mode    string
		want    bool
		wantErr bool
	}{
		{nil, "auto", false, false},
		{enabled, "", true, false},
		{enabled, "auto", true, false},
		{disabled, "auto", false, false},
		{disabled, "on", true, false},
		{enabled, "off", false, false},
		{enabled, "sometimes", false, true},
	}
	for _, tc := range cases {
		got, err := resolveHardwareMode(tc.profile, tc.mode)
		if (err != nil) != tc.wantErr {
			t.Fatalf("mode %q on %v: err=%v", tc.mode, tc.profile, err)
		}
		if got != tc.want {
			t.Fatalf("mode %q: got %v want %v", tc.mode, got, tc.want)
		}
	}
	if got := hardwareIntervalSeconds(enabled); got != 5 {
		t.Fatalf("interval = %d", got)
	}
	if got := hardwareIntervalSeconds(nil); got != 10 {
		t.Fatalf("default interval = %d", got)
	}
}

func TestDecodeSpanEvent(t *testing.T) {
	want := rawSpanEvent{
		StartNS: 100, DurNS: 25, PID: 42, TID: 43, Function: 7, Flags: blockingFlagOffCPU,
		OffCPUNS: 10, FutexNS: 4, Size: 4096, Kind: 2,
	}
	var buf bytes.Buffer
	if err := binary.Write(&buf, binary.LittleEndian, want); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 64 {
		t.Fatalf("encoded span event = %d bytes, want 64", buf.Len())
	}
	got, err := decodeSpanEvent(buf.Bytes())
	if err != nil {
		t.Fatalf("decodeSpanEvent: %v", err)
	}
	if got != want {
		t.Fatalf("event = %+v, want %+v", got, want)
	}
	if _, err := decodeSpanEvent(buf.Bytes()[:8]); err == nil {
		t.Fatal("expected short event error")
	}
}

func TestApplyBlockingSample(t *testing.T) {
	var span runlog.Span
	applyBlockingSample(&span, rawSpanEvent{Flags: blockingFlagOffCPU | blockingFlagFutex, OffCPUNS: 7, FutexNS: 3})
	if span.OffCPUNS == nil || *span.OffCPUNS != 7 {
		t.Fatalf("offcpu = %v", span.OffCPUNS)
	}
	if span.FutexNS == nil || *span.FutexNS != 3 {
		t.Fatalf("futex = %v", span.FutexNS)
	}

	var notMeasured runlog.Span
	applyBlockingSample(&notMeasured, rawSpanEvent{Flags: 0, OffCPUNS: 9, FutexNS: 9})
	if notMeasured.OffCPUNS != nil || notMeasured.FutexNS != nil {
		t.Fatal("values without a measurement flag must stay absent")
	}

	var zero runlog.Span
	applyBlockingSample(&zero, rawSpanEvent{Flags: blockingFlagOffCPU})
	if zero.OffCPUNS == nil || *zero.OffCPUNS != 0 {
		t.Fatal("a measured zero must stay present")
	}
}

func TestResolveBlocking(t *testing.T) {
	off := &config.Document{Spec: config.Spec{Probes: config.Probes{
		Sched: config.Probe{Enabled: false},
		Futex: config.Probe{Enabled: false},
	}}}
	on := &config.Document{Spec: config.Spec{Probes: config.Probes{
		Sched: config.Probe{Enabled: true},
		Futex: config.Probe{Enabled: "auto"},
	}}}
	if o, f, err := resolveBlocking(nil, BlockingAuto); err != nil || o || f {
		t.Fatalf("nil profile auto = %v,%v,%v", o, f, err)
	}
	if o, f, err := resolveBlocking(off, BlockingAuto); err != nil || o || f {
		t.Fatalf("off profile auto = %v,%v,%v", o, f, err)
	}
	if o, f, err := resolveBlocking(off, BlockingOn); err != nil || !o || !f {
		t.Fatalf("off profile on = %v,%v,%v", o, f, err)
	}
	if o, f, err := resolveBlocking(on, BlockingOff); err != nil || o || f {
		t.Fatalf("on profile off = %v,%v,%v", o, f, err)
	}
	if o, f, err := resolveBlocking(on, BlockingAuto); err != nil || !o || !f {
		t.Fatalf("on profile auto = %v,%v,%v", o, f, err)
	}
	if _, _, err := resolveBlocking(on, BlockingMode("sometimes")); err == nil {
		t.Fatal("expected unknown mode error")
	}
}

func TestRequestedFunctionsRespectsProfile(t *testing.T) {
	doc := &config.Document{Spec: config.Spec{
		Cann: config.Cann{SymbolOverrides: config.SymbolOverrides{
			Hccl: []string{"HcclAllReduce", "not-compiled"},
		}},
	}}
	functions, warnings := requestedFunctions(doc)
	if len(functions) != 1 || functions[0].Name != "HcclAllReduce" {
		t.Fatalf("functions = %+v", functions)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %+v", warnings)
	}
}

func TestProbeConfigForProfile(t *testing.T) {
	doc := &config.Document{Spec: config.Spec{Probes: config.Probes{
		Submit: config.Probe{Enabled: true, SampleRate: 64, MinDurationUS: 500},
	}}}
	fn, ok := functionByID(26)
	if !ok {
		t.Fatal("function 6 missing")
	}
	enabled, rate, minNS, countOnly := probeConfigFor(doc, fn)
	if !enabled || rate != 64 || minNS != 500000 || countOnly {
		t.Fatalf("config = enabled=%v rate=%d min=%d count_only=%v", enabled, rate, minNS, countOnly)
	}
}

func TestOptionsRejectDuplicatePID(t *testing.T) {
	opts := Options{PIDs: []int{1, 1}}
	if err := opts.normalize(); err == nil {
		t.Fatal("expected duplicate pid error")
	}
}

func TestSupportedFunctionsAreContiguous(t *testing.T) {
	functions := SupportedFunctions()
	if len(functions) != 44 {
		t.Fatalf("supported functions = %d, want 44", len(functions))
	}
	for i, fn := range functions {
		if fn.ID != uint32(i+1) {
			t.Fatalf("function[%d] id = %d, want %d", i, fn.ID, i+1)
		}
		if fn.Name == "" || fn.Category == "" {
			t.Fatalf("function[%d] incomplete: %+v", i, fn)
		}
	}
}

func TestProbeConfigUsesCategoryProbe(t *testing.T) {
	doc := &config.Document{Spec: config.Spec{Probes: config.Probes{
		Sync:   config.Probe{Enabled: true, SampleRate: 2, MinDurationUS: 10},
		Event:  config.Probe{Enabled: false, SampleRate: 3, MinDurationUS: 20},
		Handle: config.Probe{Enabled: true, SampleRate: 4, MinDurationUS: 30},
		Memory: config.Probe{Enabled: true, SampleRate: 5, MinDurationUS: 40},
		Submit: config.Probe{Enabled: true, SampleRate: 6, MinDurationUS: 50},
		Hccl:   config.Probe{Enabled: true, SampleRate: 7, MinDurationUS: 60},
	}}}
	cases := []struct {
		name    string
		enabled bool
		rate    uint32
		minNS   uint64
	}{
		{"aclrtSynchronizeStream", true, 2, 10000},
		{"aclrtRecordEvent", false, 3, 20000},
		{"aclrtSetDevice", true, 4, 30000},
		{"aclrtMalloc", true, 5, 40000},
		{"aclrtMemcpyAsync", true, 6, 50000},
		{"HcclAllReduce", true, 7, 60000},
	}
	for _, testCase := range cases {
		var fn Function
		for _, candidate := range supportedFunctions {
			if candidate.Name == testCase.name {
				fn = candidate
				break
			}
		}
		if fn.Name == "" {
			t.Fatalf("missing function %s", testCase.name)
		}
		enabled, rate, minNS, _ := probeConfigFor(doc, fn)
		if enabled != testCase.enabled || rate != testCase.rate || minNS != testCase.minNS {
			t.Fatalf("%s config = enabled=%v rate=%d min=%d, want enabled=%v rate=%d min=%d",
				testCase.name, enabled, rate, minNS, testCase.enabled, testCase.rate, testCase.minNS)
		}
	}
}

// TestEnabledFunctionsDropsDefaultOffGroup verifies that the sync_wait probes
// are not even attached while their group is disabled, so the default costs
// nothing, while legacy functions keep their previous always-attached behaviour.
func TestEnabledFunctionsDropsDefaultOffGroup(t *testing.T) {
	doc := &config.Document{Spec: config.Spec{Probes: config.Probes{
		SyncWait: config.Probe{Enabled: false},
	}}}
	var newProbes, legacy []Function
	for _, fn := range supportedFunctions {
		if fn.ProbeGroup == probeGroupSyncWait {
			newProbes = append(newProbes, fn)
		}
	}
	legacy = append(legacy, supportedFunctions[0])
	kept, disabled := enabledFunctions(doc, append(append([]Function{}, legacy...), newProbes...))
	if len(kept) != 1 || kept[0].Name != supportedFunctions[0].Name {
		t.Fatalf("kept = %+v", kept)
	}
	if len(disabled) != len(newProbes) {
		t.Fatalf("disabled = %v, want %d entries", disabled, len(newProbes))
	}

	doc.Spec.Probes.SyncWait = config.Probe{Enabled: true, SampleRate: 16}
	kept, disabled = enabledFunctions(doc, newProbes)
	if len(kept) != len(newProbes) || len(disabled) != 0 {
		t.Fatalf("enabled group: kept=%d disabled=%v", len(kept), disabled)
	}

	// A nil profile keeps every legacy probe but still leaves the opt-in group off.
	kept, _ = enabledFunctions(nil, append(append([]Function{}, legacy...), newProbes...))
	if len(kept) != 1 {
		t.Fatalf("nil profile kept = %+v", kept)
	}
}

// TestSyncWaitGroupIsIndependent makes sure the new probes are gated by their
// own switch: enabling the existing sync/memory groups must NOT turn them on,
// and enabling sync_wait must not leak into the existing groups.
func TestSyncWaitGroupIsIndependent(t *testing.T) {
	doc := &config.Document{Spec: config.Spec{Probes: config.Probes{
		Sync:     config.Probe{Enabled: true, SampleRate: 2, MinDurationUS: 10},
		Memory:   config.Probe{Enabled: true, SampleRate: 4, MinDurationUS: 20},
		SyncWait: config.Probe{Enabled: false},
	}}}
	byName := map[string]Function{}
	for _, fn := range supportedFunctions {
		byName[fn.Name] = fn
	}
	for _, name := range []string{"rtEventSynchronize", "rtStreamSynchronize", "aclrtMemsetAsync"} {
		fn, ok := byName[name]
		if !ok {
			t.Fatalf("missing function %s", name)
		}
		if enabled, _, _, _ := probeConfigFor(doc, fn); enabled {
			t.Fatalf("%s default = enabled=%v, want disabled", name, enabled)
		}
	}

	doc.Spec.Probes.SyncWait = config.Probe{Enabled: true, SampleRate: 16}
	fn := byName["rtEventSynchronize"]
	if enabled, rate, _, _ := probeConfigFor(doc, fn); !enabled || rate != 16 {
		t.Fatalf("rtEventSynchronize enabled = enabled=%v rate=%d, want enabled at rate 16", enabled, rate)
	}
	// The existing sync function must still follow the sync group, not sync_wait.
	if enabled, rate, _, _ := probeConfigFor(doc, byName["aclrtSynchronizeStream"]); !enabled || rate != 2 {
		t.Fatalf("aclrtSynchronizeStream config = enabled=%v rate=%d", enabled, rate)
	}
}

// The BPF map update requires the marshalled Go value to be exactly
// sizeof(struct probe_cfg). A mismatch makes every attach fail with
// "doesn't marshal to N bytes" before a single probe is attached.
func TestProbeConfigMarshalsToBPFStructSize(t *testing.T) {
	const cSize = 16 // sizeof(struct probe_cfg): u32 + u32 + u64
	if got := binary.Size(probeConfig{}); got != cSize {
		t.Fatalf("binary.Size(probeConfig) = %d, want %d (must match sizeof(struct probe_cfg))", got, cSize)
	}
}
