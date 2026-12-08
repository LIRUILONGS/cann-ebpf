package profile

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cann-ebpf/internal/device"
	"cann-ebpf/internal/runlog"
)

func int64Ptr(v int64) *int64 { return &v }

func spanFixture(id string, pid, tid int, start, end int64, function, category string) runlog.Span {
	return runlog.Span{
		Schema: runlog.SpanSchemaV1, RunID: "run-1", Profile: "p",
		TsNS: start, StartNS: start, EndNS: end, PID: pid, TID: tid, TGID: pid,
		Function: function, Category: category, DurationNS: end - start, SpanID: id,
	}
}

func TestOpFromSpanWallFallsBackToEndMinusStart(t *testing.T) {
	span := spanFixture("s1", 1, 2, 100, 160, "fn", "sync")
	span.DurationNS = 0
	op := OpFromSpan(span)
	if op.WallNS != 60 || !op.WallMeasured {
		t.Fatalf("wall = %d measured=%v, want 60/true", op.WallNS, op.WallMeasured)
	}
	if op.Kind != "span" || op.Source != SourceSpan {
		t.Fatalf("op = %+v", op)
	}
}

func TestWallWithoutAnyTimingIsUnmeasured(t *testing.T) {
	// No duration_ns, no start/end: the wall measure must be "unknown", not 0.
	op := OpFromSpan(runlog.Span{
		Schema: runlog.SpanSchemaV1, RunID: "r", Profile: "p", TsNS: 5, PID: 1, TID: 2, TGID: 1,
		Function: "fn", Category: "sync", SpanID: "s",
	})
	if op.WallMeasured {
		t.Fatalf("wall should be unmeasured: %+v", op)
	}
	result := NewResult(View{Stack: []string{DimFunction}, Measure: MeasureWall})
	result.add(op)
	if result.Unmeasured != 1 || result.Measured != 0 || result.Total != 0 {
		t.Fatalf("counters = %+v", result)
	}
}

func TestViewFoldInclusiveAndExclusive(t *testing.T) {
	view, err := Preset("function")
	if err != nil {
		t.Fatal(err)
	}
	result := NewResult(view)
	result.add(OpFromSpan(spanFixture("a", 1, 10, 0, 100, "aclrtSynchronizeStream", "sync")))
	result.add(OpFromSpan(spanFixture("b", 1, 10, 0, 100, "aclrtSynchronizeStream", "sync")))
	result.add(OpFromSpan(spanFixture("c", 1, 11, 0, 50, "aclrtMalloc", "memory")))

	if result.Total != 250 {
		t.Fatalf("total = %d, want 250", result.Total)
	}
	if len(result.Samples) != 2 {
		t.Fatalf("folded paths = %d, want 2: %+v", len(result.Samples), result.Samples)
	}
	leaves := result.TopLeaves(5)
	if len(leaves) != 2 || leaves[0].Frame != "function:aclrtSynchronizeStream" || leaves[0].Value != 200 {
		t.Fatalf("leaf ranking = %+v", leaves)
	}
}

func TestUnmeasuredOffCPUIsNotZero(t *testing.T) {
	view := View{Name: "thread", Stack: []string{DimThread}, Measure: MeasureOffCPU}
	measured := spanFixture("a", 1, 10, 0, 100, "fn", "sync")
	measured.OffCPUNS = int64Ptr(80)
	unmeasured := spanFixture("b", 1, 11, 0, 100, "fn", "sync") // nil offcpu
	result := NewResult(view)
	result.add(OpFromSpan(measured))
	result.add(OpFromSpan(unmeasured))

	if result.Measured != 1 || result.Unmeasured != 1 {
		t.Fatalf("completeness counters = measured %d unmeasured %d", result.Measured, result.Unmeasured)
	}
	if result.Total != 80 {
		t.Fatalf("total = %d, want only the measured 80", result.Total)
	}
	if Completeness(result) != 0.5 {
		t.Fatalf("completeness = %v, want 0.5", Completeness(result))
	}
}

func TestCompletenessIgnoresMinValueThreshold(t *testing.T) {
	base := View{Stack: []string{DimFunction}, Measure: MeasureWall, Filter: Filter{MinValue: 0}}
	withThreshold := base
	withThreshold.Filter.MinValue = 1000
	for _, view := range []View{base, withThreshold} {
		result := NewResult(view)
		result.add(OpFromSpan(spanFixture("a", 1, 10, 0, 100, "fn", "sync")))
		result.add(OpFromSpan(spanFixture("b", 1, 10, 0, 50, "fn", "sync")))
		if Completeness(result) != 1 {
			t.Fatalf("min_value=%d completeness = %v, want 1 (all applicable ops were measured)", view.Filter.MinValue, Completeness(result))
		}
	}
}

func TestDeviceMeasureOnlyAppliesToDeviceOps(t *testing.T) {
	view, _ := Preset("device")
	result := NewResult(view)
	result.add(OpFromSpan(spanFixture("a", 1, 10, 0, 100, "fn", "sync")))
	result.add(OpFromDevice(device.Span{
		Schema: device.SchemaV1, Kind: device.KindKernel, Name: "ffn",
		DeviceID: 2, StartNS: 0, EndNS: 40, DurationNS: 40,
	}))
	if result.NotApplicable != 1 || result.Measured != 1 {
		t.Fatalf("counters = %+v", result)
	}
	if result.Total != 40 {
		t.Fatalf("total = %d, want 40", result.Total)
	}
}

func TestFilterAndMinValue(t *testing.T) {
	view := View{
		Name: "function", Stack: []string{DimFunction}, Measure: MeasureWall,
		Filter: Filter{Categories: []string{"sync"}, MinValue: 50},
	}
	result := NewResult(view)
	result.add(OpFromSpan(spanFixture("a", 1, 10, 0, 100, "syncfn", "sync")))
	result.add(OpFromSpan(spanFixture("b", 1, 10, 0, 10, "tinyfn", "sync")))
	result.add(OpFromSpan(spanFixture("c", 1, 10, 0, 100, "memfn", "memory")))
	if result.Filtered != 1 {
		t.Fatalf("filtered = %d, want 1", result.Filtered)
	}
	if result.BelowMin != 1 {
		t.Fatalf("below_min = %d, want 1", result.BelowMin)
	}
	if result.Total != 100 {
		t.Fatalf("total = %d, want 100", result.Total)
	}
}

func TestMissingDeviceIDIsNotFabricatedAsCardZero(t *testing.T) {
	// A host span without dev_id must not be attributed to davinci0.
	op := OpFromSpan(spanFixture("a", 1, 10, 0, 100, "fn", "sync"))
	if value, _ := op.Dim(DimDevice); value != "(unknown-device)" {
		t.Fatalf("missing dev_id rendered as %q", value)
	}
	// A device-side record with device_id=0 is a real card 0.
	dev := OpFromDevice(device.Span{Schema: device.SchemaV1, Kind: device.KindKernel, DeviceID: 0})
	if value, _ := dev.Dim(DimDevice); value != "davinci0" {
		t.Fatalf("device record rendered as %q", value)
	}
}

func TestPathEscapesSemicolonInValue(t *testing.T) {
	view := View{Stack: []string{DimThread}, Measure: MeasureWall}
	op := Op{
		Source: SourceSpan, ThreadName: "worker;tp", WallNS: 1, WallMeasured: true, Kind: "span",
	}
	if got := view.Path(op); strings.Contains(got, ";tp") {
		t.Fatalf("value semicolon broke the frame separator: %q", got)
	}
}

func TestViewRejectsBadStackAndMeasure(t *testing.T) {
	if err := (View{Stack: []string{"nope"}, Measure: MeasureWall}).Validate(); err == nil {
		t.Fatal("expected unknown dimension to fail")
	}
	if err := (View{Stack: []string{DimFunction}, Measure: "bytes"}).Validate(); err == nil {
		t.Fatal("expected unknown measure to fail")
	}
	if err := (View{Stack: []string{DimFunction, DimFunction}, Measure: MeasureWall}).Validate(); err == nil {
		t.Fatal("expected duplicate dimension to fail")
	}
}

func TestDiscoverRunsAndBuildAcrossRuns(t *testing.T) {
	root := t.TempDir()
	writeRun(t, root, "run-a", []string{
		`{"schema":"cann.span.v1","run_id":"run-a","profile":"p","ts_ns":10,"start_ns":10,"end_ns":110,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":100,"span_id":"s1"}`,
	})
	writeRun(t, root, "run-b", []string{
		`{"schema":"cann.span.v1","run_id":"run-b","profile":"p","ts_ns":10,"start_ns":10,"end_ns":60,"pid":1,"tid":3,"tgid":1,"function":"A","category":"sync","duration_ns":50,"span_id":"s2"}`,
	})

	runs, warnings, err := DiscoverRuns([]string{root})
	if err != nil {
		t.Fatalf("discover: %v (warnings %v)", err, warnings)
	}
	if len(runs) != 2 {
		t.Fatalf("runs = %d, want 2", len(runs))
	}
	if runs[0].RunID != "run-a" || runs[1].RunID != "run-b" {
		t.Fatalf("run order = %+v", runs)
	}

	view, _ := Preset("run")
	view.Stack = []string{DimRun, DimFunction}
	result, err := Build(runs, view, LoadOptions{Spans: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 150 {
		t.Fatalf("cross-run total = %d, want 150", result.Total)
	}
	if len(result.Samples) != 2 {
		t.Fatalf("cross-run paths should not fold across run ids: %+v", result.Samples)
	}
}

func TestDiscoverRunsDeduplicatesSameDirectory(t *testing.T) {
	dir := t.TempDir()
	writeRun(t, dir, "only", []string{
		`{"schema":"cann.span.v1","run_id":"only","profile":"p","ts_ns":1,"start_ns":1,"end_ns":2,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":1,"span_id":"s"}`,
	})
	runs, _, err := DiscoverRuns([]string{filepath.Join(dir, "only"), filepath.Join(dir, "only")})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1 (dedupe by identity)", len(runs))
	}
	view, _ := Preset("function")
	result, err := Build(runs, view, LoadOptions{Spans: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 1 {
		t.Fatalf("total = %d, want 1 (no double counting)", result.Total)
	}
}

func TestDiscoverRunsRejectsNonEvidenceFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(path, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DiscoverRuns([]string{path}); err == nil {
		t.Fatal("expected non-evidence file to be rejected")
	}
}

func TestBuildFoldsRepeatedPathToSingleSample(t *testing.T) {
	run := t.TempDir()
	lines := make([]string, 0, 2000)
	for i := 0; i < 2000; i++ {
		lines = append(lines, `{"schema":"cann.span.v1","run_id":"r","profile":"p","ts_ns":1,"start_ns":1,"end_ns":2,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":1,"span_id":"s"}`)
	}
	writeRunLines(t, run, lines)
	runs, _, err := DiscoverRuns([]string{run})
	if err != nil {
		t.Fatal(err)
	}
	view, _ := Preset("function")
	result, err := Build(runs, view, LoadOptions{Spans: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Ops != 2000 || len(result.Samples) != 1 {
		t.Fatalf("ops=%d paths=%d, want 2000 ops and 1 path", result.Ops, len(result.Samples))
	}
}

func TestBuildReadsNothingWhenBothStreamsDisabled(t *testing.T) {
	dir := t.TempDir()
	writeRun(t, dir, "run", []string{
		`{"schema":"cann.span.v1","run_id":"run","profile":"p","ts_ns":1,"start_ns":1,"end_ns":2,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":1,"span_id":"s"}`,
	})
	runs, _, err := DiscoverRuns([]string{filepath.Join(dir, "run")})
	if err != nil {
		t.Fatal(err)
	}
	view, _ := Preset("function")
	result, err := Build(runs, view, LoadOptions{Spans: false, Device: false})
	if err != nil {
		t.Fatal(err)
	}
	if result.Ops != 0 || len(result.Samples) != 0 {
		t.Fatalf("both streams disabled must read nothing: %+v", result)
	}
}

func TestBuildReportsTruncatedEvidence(t *testing.T) {
	dir := t.TempDir()
	writeRun(t, dir, "run", []string{
		`{"schema":"cann.span.v1","run_id":"run","profile":"p","ts_ns":1,"start_ns":1,"end_ns":2,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":1,"span_id":"s"}`,
		`{"truncated":`,
	})
	runs, _, err := DiscoverRuns([]string{filepath.Join(dir, "run")})
	if err != nil {
		t.Fatal(err)
	}
	view, _ := Preset("function")
	result, buildErr := Build(runs, view, LoadOptions{Spans: true})
	if buildErr == nil {
		t.Fatal("expected truncated evidence to return an error")
	}
	if result.Ops != 1 {
		t.Fatalf("partial result should keep the readable record, ops=%d", result.Ops)
	}
}

// --- pprof wire-format verification (no external dependency) ---

type pbField struct {
	field  int
	wire   int
	varint uint64
	bytes  []byte
}

func parsePB(t *testing.T, data []byte) []pbField {
	t.Helper()
	var fields []pbField
	for i := 0; i < len(data); {
		key, n := readVarint(t, data, i)
		i = n
		field := int(key >> 3)
		wire := int(key & 7)
		switch wire {
		case 0:
			value, next := readVarint(t, data, i)
			i = next
			fields = append(fields, pbField{field: field, wire: wire, varint: value})
		case 2:
			length, next := readVarint(t, data, i)
			i = next
			if i+int(length) > len(data) {
				t.Fatalf("field %d length %d exceeds buffer", field, length)
			}
			fields = append(fields, pbField{field: field, wire: wire, bytes: data[i : i+int(length)]})
			i += int(length)
		default:
			t.Fatalf("unexpected wire type %d", wire)
		}
	}
	return fields
}

func readVarint(t *testing.T, data []byte, i int) (uint64, int) {
	t.Helper()
	var value uint64
	var shift uint
	for {
		if i >= len(data) {
			t.Fatal("truncated varint")
		}
		b := data[i]
		i++
		value |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return value, i
		}
		shift += 7
		if shift > 63 {
			t.Fatal("varint too long")
		}
	}
}

func TestPProfWireInvariants(t *testing.T) {
	view := View{Stack: []string{DimCategory, DimFunction}, Measure: MeasureWall}
	result := NewResult(view)
	result.add(OpFromSpan(spanFixture("a", 1, 10, 0, 100, "aclrtSynchronizeStream", "sync")))

	var buf bytes.Buffer
	if err := writePProfAt(&buf, result, false, 12345); err != nil {
		t.Fatal(err)
	}
	fields := parsePB(t, buf.Bytes())

	// String table.
	var stringTable []string
	for _, f := range fields {
		if f.field == fieldProfileStringTab {
			stringTable = append(stringTable, string(f.bytes))
		}
	}
	if len(stringTable) == 0 || stringTable[0] != "" {
		t.Fatalf("string_table[0] must be empty, got %q", stringTable)
	}

	// sample_type must reference valid string indices and be the first field.
	if len(fields) == 0 || fields[0].field != fieldProfileSampleType {
		t.Fatalf("first field = %+v, want sample_type", fields)
	}
	stFields := parsePB(t, fields[0].bytes)
	for _, f := range stFields {
		if f.varint >= uint64(len(stringTable)) {
			t.Fatalf("sample_type string index %d out of range %d", f.varint, len(stringTable))
		}
	}

	// Functions and locations.
	functionNames := map[uint64]string{}
	for _, f := range fields {
		if f.field != fieldProfileFunction {
			continue
		}
		inner := parsePB(t, f.bytes)
		var id, name uint64
		for _, g := range inner {
			switch g.field {
			case 1:
				id = g.varint
			case 2:
				name = g.varint
			}
		}
		if id == 0 {
			t.Fatal("function id 0 is invalid")
		}
		if name >= uint64(len(stringTable)) {
			t.Fatalf("function name index %d out of range", name)
		}
		functionNames[id] = stringTable[name]
	}
	locationFunctions := map[uint64]uint64{}
	for _, f := range fields {
		if f.field != fieldProfileLocation {
			continue
		}
		inner := parsePB(t, f.bytes)
		var id uint64
		for _, g := range inner {
			switch g.field {
			case 1:
				id = g.varint
			case 4:
				line := parsePB(t, g.bytes)
				for _, l := range line {
					if l.field == 1 {
						locationFunctions[id] = l.varint
					}
				}
			}
		}
		if id == 0 {
			t.Fatal("location id 0 is invalid")
		}
	}
	for locID, fnID := range locationFunctions {
		if _, ok := functionNames[fnID]; !ok {
			t.Fatalf("location %d points at unknown function %d", locID, fnID)
		}
	}

	// Samples: every location must exist, and location_id[0] must be the leaf
	// frame ("function:aclrtSynchronizeStream").
	sampleCount := 0
	for _, f := range fields {
		if f.field != fieldProfileSample {
			continue
		}
		sampleCount++
		inner := parsePB(t, f.bytes)
		var locIDs []uint64
		var values []uint64
		for _, g := range inner {
			switch g.field {
			case 1:
				locIDs = append(locIDs, g.varint)
			case 2:
				values = append(values, g.varint)
			}
		}
		if len(locIDs) != 2 {
			t.Fatalf("sample location ids = %v, want 2 frames", locIDs)
		}
		if len(values) != 1 || values[0] != 100 {
			t.Fatalf("sample value = %v, want [100]", values)
		}
		for _, locID := range locIDs {
			if _, ok := locationFunctions[locID]; !ok {
				t.Fatalf("sample references unknown location %d", locID)
			}
		}
		leaf := functionNames[locationFunctions[locIDs[0]]]
		if leaf != "function:aclrtSynchronizeStream" {
			t.Fatalf("location_id[0] must be the leaf frame, got %q", leaf)
		}
	}
	if sampleCount != 1 {
		t.Fatalf("samples = %d, want 1", sampleCount)
	}
}

func TestPProfGzipMatchesRawBytes(t *testing.T) {
	view := View{Stack: []string{DimFunction}, Measure: MeasureWall}
	result := NewResult(view)
	result.add(OpFromSpan(spanFixture("a", 1, 10, 0, 100, "fn", "sync")))

	var rawBuf bytes.Buffer
	if err := writePProfAt(&rawBuf, result, false, 42); err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	if err := writePProfAt(&gzBuf, result, true, 42); err != nil {
		t.Fatal(err)
	}
	if len(gzBuf.Bytes()) < 2 || gzBuf.Bytes()[0] != 0x1f || gzBuf.Bytes()[1] != 0x8b {
		t.Fatalf("gzip magic missing: % x", gzBuf.Bytes()[:2])
	}
	reader, err := gzip.NewReader(bytes.NewReader(gzBuf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	decompressed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decompressed, rawBuf.Bytes()) {
		t.Fatal("gzip payload does not match the raw protobuf")
	}
}

func TestPProfEmptyProfileIsValidAndHasEmptyStringTableZero(t *testing.T) {
	result := NewResult(View{Stack: []string{DimFunction}, Measure: MeasureWall})
	var buf bytes.Buffer
	if err := writePProfAt(&buf, result, false, 1); err != nil {
		t.Fatal(err)
	}
	fields := parsePB(t, buf.Bytes())
	sawTable := false
	for _, f := range fields {
		if f.field == fieldProfileStringTab {
			sawTable = true
			if len(f.bytes) != 0 {
				t.Fatalf("first string table entry = %q, want empty", f.bytes)
			}
			break
		}
	}
	if !sawTable {
		t.Fatal("empty profile must still carry a string table")
	}
}

func TestWriteJSONIncludesSchema(t *testing.T) {
	view, _ := Preset("function")
	result := NewResult(view)
	result.add(OpFromSpan(spanFixture("a", 1, 10, 0, 100, "fn", "sync")))
	var buf bytes.Buffer
	if err := WriteJSON(&buf, result); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Schema string `json:"schema"`
		Total  int64  `json:"total"`
	}
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Schema != SchemaV1 || decoded.Total != 100 {
		t.Fatalf("decoded = %+v", decoded)
	}
}

func TestWriteFoldedFormat(t *testing.T) {
	view := View{Stack: []string{DimCategory, DimFunction}, Measure: MeasureWall}
	result := NewResult(view)
	result.add(OpFromSpan(spanFixture("a", 1, 10, 0, 100, "fn", "sync")))
	var buf bytes.Buffer
	if err := WriteFolded(&buf, result); err != nil {
		t.Fatal(err)
	}
	want := "category:sync;function:fn 100\n"
	if buf.String() != want {
		t.Fatalf("folded = %q, want %q", buf.String(), want)
	}
}

func TestDiscoverRunsWarnsAboutWrapperDirectories(t *testing.T) {
	root := t.TempDir()
	// Wrapper layout: runs/<name>/attach/spans.jsonl
	writeRun(t, filepath.Join(root, "wrapper"), "attach", []string{
		`{"schema":"cann.span.v1","run_id":"w","profile":"p","ts_ns":1,"start_ns":1,"end_ns":2,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":1,"span_id":"s"}`,
	})
	// One direct run so discovery succeeds.
	writeRun(t, root, "direct", []string{
		`{"schema":"cann.span.v1","run_id":"d","profile":"p","ts_ns":1,"start_ns":1,"end_ns":2,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":1,"span_id":"s"}`,
	})
	runs, warnings, err := DiscoverRuns([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].RunID != "direct" {
		t.Fatalf("runs = %+v, want only the direct run", runs)
	}
	if len(warnings) == 0 || !strings.Contains(warnings[0], "嵌套目录") {
		t.Fatalf("expected nested-evidence warning, got %v", warnings)
	}
}

func TestDiscoverRunsNestedOnlyFailsWithHint(t *testing.T) {
	root := t.TempDir()
	writeRun(t, filepath.Join(root, "wrapper"), "attach", []string{
		`{"schema":"cann.span.v1","run_id":"w","profile":"p","ts_ns":1,"start_ns":1,"end_ns":2,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":1,"span_id":"s"}`,
	})
	_, _, err := DiscoverRuns([]string{root})
	if err == nil || !strings.Contains(err.Error(), "pass that directory explicitly") {
		t.Fatalf("error = %v, want nested hint", err)
	}
}

func writeRun(t *testing.T, root, dir string, lines []string) {
	t.Helper()
	writeRunLines(t, filepath.Join(root, dir), lines)
}

func writeRunLines(t *testing.T, dir string, lines []string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, spansFile), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
