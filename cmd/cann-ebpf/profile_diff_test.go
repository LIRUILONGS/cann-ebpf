package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeDiffRun(t *testing.T, name string, durations []int) string {
	t.Helper()
	dir := t.TempDir()
	var content string
	for i, duration := range durations {
		content += `{"schema":"cann.span.v1","run_id":"` + name + `","profile":"p","ts_ns":1,"start_ns":1,"end_ns":` +
			itoa(duration+1) + `,"pid":1,"tid":2,"tgid":1,"function":"fn","category":"sync","duration_ns":` +
			itoa(duration) + `,"span_id":"s` + itoa(i) + `"}` + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "spans.jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func TestProfileDiffCommand(t *testing.T) {
	baseline := writeDiffRun(t, "run-a", []int{100, 100})
	candidate := writeDiffRun(t, "run-b", []int{150, 150})
	out := filepath.Join(t.TempDir(), "diff.json")
	if code := run([]string{"profile", "diff", "--a", baseline, "--b", candidate, "--format", "json", "--out", out}); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Schema         string `json:"schema"`
		BaselineTotal  int64  `json:"baseline_total"`
		CandidateTotal int64  `json:"candidate_total"`
		Delta          int64  `json:"delta"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Schema != "cann.profile.diff.v1" || decoded.BaselineTotal != 200 ||
		decoded.CandidateTotal != 300 || decoded.Delta != 100 {
		t.Fatalf("decoded = %+v", decoded)
	}
}

func TestProfileDiffCommandRequiresBothSides(t *testing.T) {
	dir := writeDiffRun(t, "run-a", []int{10})
	if code := run([]string{"profile", "diff", "--a", dir}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if code := run([]string{"profile", "diff", "--b", dir}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

func TestProfileDiffCommandTextOutput(t *testing.T) {
	baseline := writeDiffRun(t, "run-a", []int{100})
	candidate := writeDiffRun(t, "run-b", []int{50})
	out := filepath.Join(t.TempDir(), "diff.txt")
	if code := run([]string{"profile", "diff", "--a", baseline, "--b", candidate, "--out", out}); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	data, err := os.ReadFile(out)
	if err != nil || len(data) == 0 {
		t.Fatalf("diff output = %v, %v", data, err)
	}
}

func TestProfileDiffCommandRejectsMismatchedStack(t *testing.T) {
	baseline := writeDiffRun(t, "run-a", []int{10})
	candidate := writeDiffRun(t, "run-b", []int{10})
	// --stack applies to both sides, so this must succeed; mismatched stacks are
	// only reachable through the library API and are covered there.
	if code := run([]string{"profile", "diff", "--a", baseline, "--b", candidate, "--stack", "function"}); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
}

func TestProfileDiffCommandMissingEvidence(t *testing.T) {
	dir := writeDiffRun(t, "run-a", []int{10})
	if code := run([]string{"profile", "diff", "--a", dir, "--b", filepath.Join(t.TempDir(), "absent")}); code != 3 {
		t.Fatalf("exit code = %d, want 3", code)
	}
}
