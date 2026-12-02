package ops

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// syntheticTrace is a hand-built Chrome trace with a 1.000 s window so the
// expected per-second and per-token numbers are exact and easy to read.
//
//	tid 101: [0,100ms] then [200ms,250ms] -> busy 150ms, gap 100ms, span 250ms
//	tid 202: [400,600] [700,800] [900,1000] -> busy 400ms, gap 200ms, span 600ms
const syntheticTrace = `[
{"name":"aclrtMemcpyAsync","pid":100,"tid":101,"ts":"0.000","ph":"X","dur":100000000.0,"args":{"dst":"0x1"}},
{"name":"aclrtMemcpyAsync","pid":100,"tid":101,"ts":"200000000.000","ph":"X","dur":50000000.0},
{"name":"rtEventSynchronize","pid":100,"tid":202,"ts":"400000000.000","ph":"X","dur":200000000.0,"args":{"s":"a}b,c","q":"say \"hi\""}},
{"name":"rtEventSynchronize","pid":100,"tid":202,"ts":"700000000.000","ph":"X","dur":100000000.0},
{"name":"rtEventSynchronize","pid":100,"tid":202,"ts":"900000000.000","ph":"X","dur":100000000.0}
]`

func writeTempTrace(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func near(t *testing.T, label string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
}

func TestAggregateByNameAndPerToken(t *testing.T) {
	path := writeTempTrace(t, "trace.json", syntheticTrace)
	events, err := ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("events = %d, want 5", len(events))
	}
	res := Aggregate(events, 100, []string{path})
	if res.Schema != "cann.ops.v1" {
		t.Fatalf("schema = %q", res.Schema)
	}
	if res.TotalEvents != 5 {
		t.Fatalf("total events = %d", res.TotalEvents)
	}
	near(t, "window_s", res.WindowS, 1)

	byName := map[string]NameRow{}
	for _, row := range res.ByName {
		byName[row.Name] = row
	}
	memcpy, ok := byName["aclrtMemcpyAsync"]
	if !ok {
		t.Fatal("aclrtMemcpyAsync missing")
	}
	if memcpy.Count != 2 {
		t.Fatalf("memcpy count = %d", memcpy.Count)
	}
	near(t, "memcpy sum_dur_ms", memcpy.SumDurMS, 150)
	near(t, "memcpy per_second", memcpy.PerSecond, 2)
	near(t, "memcpy per_token", memcpy.PerToken, 0.02)
	near(t, "memcpy sum_dur_per_token_ns", memcpy.SumDurPerTokenNS, 1.5e6)
	near(t, "memcpy share_pct", memcpy.SharePct, 150.0/550.0*100)

	sync, ok := byName["rtEventSynchronize"]
	if !ok {
		t.Fatal("rtEventSynchronize missing")
	}
	if sync.Count != 3 {
		t.Fatalf("sync count = %d", sync.Count)
	}
	near(t, "sync sum_dur_ms", sync.SumDurMS, 400)
	near(t, "sync per_second", sync.PerSecond, 3)
	near(t, "sync per_token", sync.PerToken, 0.03)

	// Longest total duration must sort first.
	if len(res.ByName) < 2 || res.ByName[0].Name != "rtEventSynchronize" {
		t.Fatalf("by_name order = %+v", res.ByName)
	}
}

func TestAggregateThreadBusyGap(t *testing.T) {
	events, err := ParseFile(writeTempTrace(t, "trace.json", syntheticTrace))
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	res := Aggregate(events, 0, nil)
	byThread := map[int64]ThreadRow{}
	for _, row := range res.ByThread {
		byThread[row.TID] = row
	}
	a := byThread[101]
	if a.Events != 2 {
		t.Fatalf("tid 101 events = %d", a.Events)
	}
	near(t, "tid101 busy_ms", a.BusyMS, 150)
	near(t, "tid101 gap_ms", a.GapMS, 100)
	near(t, "tid101 span_ms", a.SpanMS, 250)
	near(t, "tid101 idle", a.IdleRatio, 0.4)

	b := byThread[202]
	if b.Events != 3 {
		t.Fatalf("tid 202 events = %d", b.Events)
	}
	near(t, "tid202 busy_ms", b.BusyMS, 400)
	near(t, "tid202 gap_ms", b.GapMS, 200)
	near(t, "tid202 span_ms", b.SpanMS, 600)
	near(t, "tid202 idle", b.IdleRatio, 200.0/600.0)

	// Largest gap must surface first.
	if len(res.ByThread) < 2 || res.ByThread[0].TID != 202 {
		t.Fatalf("by_thread order = %+v", res.ByThread)
	}
}

func TestAggregateWithoutTokensHasNoPerToken(t *testing.T) {
	events, err := ParseFile(writeTempTrace(t, "trace.json", syntheticTrace))
	if err != nil {
		t.Fatal(err)
	}
	res := Aggregate(events, 0, nil)
	for _, row := range res.ByName {
		if row.PerToken != 0 || row.SumDurPerTokenNS != 0 {
			t.Fatalf("per-token fields set without --tokens: %+v", row)
		}
	}
}

// TestParseReaderChunkBoundaries forces records to straddle chunk seams. With
// chunkSize 1 every frame boundary is a potential seam, which is the worst case
// for the carry logic.
func TestParseReaderChunkBoundaries(t *testing.T) {
	want, err := ParseFile(writeTempTrace(t, "trace.json", syntheticTrace))
	if err != nil {
		t.Fatal(err)
	}
	for _, chunkSize := range []int{1, 2, 3, 5, 7, 13, 31, 64} {
		var got []Event
		_, err := parseReader(strings.NewReader(syntheticTrace), chunkSize, func(e Event) error {
			got = append(got, e)
			return nil
		})
		if err != nil {
			t.Fatalf("chunk %d: %v", chunkSize, err)
		}
		if len(got) != len(want) {
			t.Fatalf("chunk %d: events = %d, want %d", chunkSize, len(got), len(want))
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("chunk %d event %d = %+v, want %+v", chunkSize, i, got[i], want[i])
			}
		}
	}
}

func TestParseReaderRejectsNonTrace(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		wantSub string
	}{
		{
			name:    "json object not array",
			input:   `{"name":"aclrtMemcpyAsync","pid":1,"tid":2,"ts":"3.0"}`,
			wantSub: "expected '['",
		},
		{
			name:    "array of non trace objects",
			input:   `[{"name":"x","pid":1}]`,
			wantSub: "not a Chrome trace event",
		},
		{
			name:    "array of strings",
			input:   `["not","traces"]`,
			wantSub: "unexpected byte",
		},
		{
			name:    "truncated record",
			input:   `[{"name":"aclrtMemcpyAsync","pid":1,"tid":2,"ts":"3.0"`,
			wantSub: "unterminated trace record",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseReader(strings.NewReader(tc.input), 5, func(Event) error { return nil })
			if err == nil {
				t.Fatal("expected an error")
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err, tc.wantSub)
			}
		})
	}
}

func TestParseFileRejectsMissingDurIsFine(t *testing.T) {
	path := writeTempTrace(t, "trace.json", `[{"name":"rtStreamSynchronize","pid":1,"tid":2,"ts":"10.0","ph":"X"}]`)
	events, err := ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if len(events) != 1 || events[0].DurNS != 0 {
		t.Fatalf("events = %+v", events)
	}
}

func TestParsePathResultFromMsprofDirectory(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "mindstudio_profiler_output")
	if err := os.MkdirAll(prof, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(prof, "msprof_20260101.json"), []byte(syntheticTrace), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := ParsePathResult(dir, 100)
	if err != nil {
		t.Fatalf("ParsePathResult: %v", err)
	}
	if res.TotalEvents != 5 || len(res.Files) != 1 {
		t.Fatalf("result = events %d files %v", res.TotalEvents, res.Files)
	}

	empty := t.TempDir()
	if _, err := ParsePathResult(empty, 0); err == nil {
		t.Fatal("expected error for directory without msprof_*.json")
	}
}

func TestResolveFilesAcceptsProfilerDir(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "mindstudio_profiler_output")
	if err := os.MkdirAll(prof, 0o755); err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(prof, "msprof_1.json")
	if err := os.WriteFile(trace, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := ResolveFiles(prof)
	if err != nil {
		t.Fatalf("ResolveFiles: %v", err)
	}
	if len(files) != 1 || files[0] != trace {
		t.Fatalf("files = %v", files)
	}
}

// TestParseFileSkipsMetadataRecords pins the real msprof shape: metadata
// ("ph":"M") and counter ("ph":"C") records are interleaved with task events and
// must be skipped, not treated as parse errors.
func TestParseFileSkipsMetadataRecords(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "msprof_meta.json")
	body := `[
{"name":"AI Core Freq","pid":1,"tid":0,"ts":"1000.000","ph":"C","args":{"MHz":1800}},
{"name":"process_name","pid":1,"tid":0,"ph":"M","args":{"name":"AI Core Freq"}},
{"name":"MatMulV2","pid":1,"tid":7,"ts":"2000.000","ph":"X","dur":120.5},
{"name":"thread_name","pid":1,"tid":7,"ph":"M","args":{"name":"worker"}},
{"name":"MemcpyAsync","pid":1,"tid":8,"ts":"3000.000","ph":"X","dur":80.0}
]`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	events, err := ParseFile(path)
	if err != nil {
		t.Fatalf("metadata records must not fail the parse: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("task events = %d, want 2 (metadata skipped)", len(events))
	}
	if events[0].Name != "MatMulV2" || events[1].Name != "MemcpyAsync" {
		t.Errorf("unexpected events: %+v", events)
	}

	// The streaming path must agree with the in-memory one, and report the skips.
	res, err := ParsePathResult(path, 0)
	if err != nil {
		t.Fatalf("streaming parse: %v", err)
	}
	if res.TotalEvents != 2 {
		t.Errorf("streamed events = %d, want 2", res.TotalEvents)
	}
	// Two metadata records plus one counter: all valid trace entries, none of
	// them a task event.
	if res.SkippedRecords != 3 {
		t.Errorf("skipped = %d, want 3", res.SkippedRecords)
	}
}
