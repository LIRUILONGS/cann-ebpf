package profile

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func resultWith(samples map[string]int64, runs ...string) Result {
	view := View{Name: "function", Stack: []string{DimFunction}, Measure: MeasureWall}
	result := NewResult(view)
	for path, value := range samples {
		result.Samples[path] = value
		result.Total += value
		result.Measured++
	}
	result.Runs = append([]string(nil), runs...)
	return result
}

func TestDiffSignedDirection(t *testing.T) {
	baseline := resultWith(map[string]int64{"function:a": 100, "function:b": 50}, "run-a")
	candidate := resultWith(map[string]int64{"function:a": 150, "function:b": 20}, "run-b")

	diff, err := Diff(baseline, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Delta != 20 || diff.BaselineTotal != 150 || diff.CandidateTotal != 170 {
		t.Fatalf("diff totals = %+v", diff)
	}
	if diff.DeltaPct == nil || *diff.DeltaPct < 13.3 || *diff.DeltaPct > 13.4 {
		t.Fatalf("delta pct = %v", diff.DeltaPct)
	}
	paths := diff.TopPaths(0)
	if len(paths) != 2 {
		t.Fatalf("paths = %+v", paths)
	}
	// Ordered by absolute delta: a (+50) first, then b (-30).
	if paths[0].Path != "function:a" || paths[0].Delta != 50 || paths[0].DeltaPct == nil {
		t.Fatalf("first path = %+v", paths[0])
	}
	if paths[1].Path != "function:b" || paths[1].Delta != -30 {
		t.Fatalf("second path = %+v", paths[1])
	}
	if len(diff.Regressions(0)) != 1 || len(diff.Improvements(0)) != 1 {
		t.Fatalf("regressions=%d improvements=%d", len(diff.Regressions(0)), len(diff.Improvements(0)))
	}
}

func TestDiffOnlyInOneSide(t *testing.T) {
	baseline := resultWith(map[string]int64{"function:a": 10}, "run-a")
	candidate := resultWith(map[string]int64{"function:b": 5}, "run-b")
	diff, err := Diff(baseline, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if diff.OnlyInBaseline != 1 || diff.OnlyInCandidate != 1 {
		t.Fatalf("only counters = %+v", diff)
	}
	for _, path := range diff.Paths {
		switch path.Path {
		case "function:a":
			if !path.OnlyInBaseline || path.Delta != -10 {
				t.Fatalf("a = %+v", path)
			}
		case "function:b":
			if !path.OnlyInCandidate || path.Delta != 5 {
				t.Fatalf("b = %+v", path)
			}
		default:
			t.Fatalf("unexpected path %q", path.Path)
		}
	}
}

func TestDiffRejectsMismatchedViews(t *testing.T) {
	baseline := resultWith(map[string]int64{"function:a": 1}, "run-a")
	candidate := resultWith(map[string]int64{"function:a": 1}, "run-b")
	candidate.View.Stack = []string{DimCategory}
	if _, err := Diff(baseline, candidate); err == nil {
		t.Fatal("expected stack mismatch to fail")
	}
	candidate = resultWith(map[string]int64{"function:a": 1}, "run-b")
	candidate.Measure = MeasureCount
	if _, err := Diff(baseline, candidate); err == nil {
		t.Fatal("expected measure mismatch to fail")
	}
}

func TestDiffWarnsOnSelfComparison(t *testing.T) {
	baseline := resultWith(map[string]int64{"function:a": 10}, "run-a")
	candidate := resultWith(map[string]int64{"function:a": 10}, "run-a")
	diff, err := Diff(baseline, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Delta != 0 {
		t.Fatalf("self diff delta = %d", diff.Delta)
	}
	if len(diff.Warnings) == 0 || !strings.Contains(diff.Warnings[0], "同一组 run") {
		t.Fatalf("expected self-comparison warning, got %v", diff.Warnings)
	}
}

func TestDiffSinks(t *testing.T) {
	baseline := resultWith(map[string]int64{"function:a": 100, "function:d": 40}, "run-a")
	candidate := resultWith(map[string]int64{"function:a": 140, "function:c": 5, "function:d": 10}, "run-b")
	diff, err := Diff(baseline, candidate)
	if err != nil {
		t.Fatal(err)
	}

	var text bytes.Buffer
	if err := WriteDiffTextTop(&text, diff, 5); err != nil {
		t.Fatal(err)
	}
	output := text.String()
	for _, want := range []string{"profile diff", "regressions", "improvements", "function:a", "+40"} {
		if !strings.Contains(output, want) {
			t.Fatalf("text output missing %q:\n%s", want, output)
		}
	}

	var jsonBuf bytes.Buffer
	if err := WriteDiffJSON(&jsonBuf, diff); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Schema string      `json:"schema"`
		Delta  int64       `json:"delta"`
		Paths  []PathDelta `json:"paths"`
	}
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Schema != DiffSchemaV1 || decoded.Delta != 15 || len(decoded.Paths) != 3 {
		t.Fatalf("decoded = %+v", decoded)
	}
}
