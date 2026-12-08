package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeProfileFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	spans := `{"schema":"cann.span.v1","run_id":"run-1","profile":"p","ts_ns":10,"start_ns":10,"end_ns":110,"pid":1,"tid":2,"tgid":1,"function":"aclrtSynchronizeStream","category":"sync","duration_ns":100,"span_id":"s1"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "spans.jsonl"), []byte(spans), 0o644); err != nil {
		t.Fatal(err)
	}
	device := `{"schema":"cann.device.v1","kind":"KERNEL","name":"FFN","device_id":0,"start_ns":10,"end_ns":60,"duration_ns":50}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "device.jsonl"), []byte(device), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProfileCommandRequiresInput(t *testing.T) {
	if code := run([]string{"profile"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

func TestProfileCommandRejectsUnknownView(t *testing.T) {
	dir := writeProfileFixture(t)
	if code := run([]string{"profile", "--input", dir, "--view", "nope"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

func TestProfileCommandRejectsBadDimension(t *testing.T) {
	dir := writeProfileFixture(t)
	if code := run([]string{"profile", "--input", dir, "--stack", "pid,nope"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}

func TestProfileCommandWritesPProf(t *testing.T) {
	dir := writeProfileFixture(t)
	out := filepath.Join(t.TempDir(), "profile.pb.gz")
	if code := run([]string{"profile", "--input", dir, "--format", "pprof", "--out", out}); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	data, err := os.ReadFile(out)
	if err != nil || len(data) < 2 {
		t.Fatalf("profile output = %v, %v", data, err)
	}
	if data[0] != 0x1f || data[1] != 0x8b {
		t.Fatalf("expected gzip magic for .gz output, got % x", data[:2])
	}
}

func TestProfileCommandWritesRawPProfWithoutGzSuffix(t *testing.T) {
	dir := writeProfileFixture(t)
	out := filepath.Join(t.TempDir(), "profile.pb")
	if code := run([]string{"profile", "--input", dir, "--format", "pprof", "--out", out}); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	data, err := os.ReadFile(out)
	if err != nil || len(data) == 0 {
		t.Fatalf("profile output = %v, %v", data, err)
	}
	if data[0] == 0x1f && len(data) > 1 && data[1] == 0x8b {
		t.Fatal("output without .gz suffix must not be gzip-compressed")
	}
}

func TestProfileCommandWritesFoldedAndJSON(t *testing.T) {
	dir := writeProfileFixture(t)
	work := t.TempDir()
	folded := filepath.Join(work, "profile.folded")
	if code := run([]string{"profile", "--input", dir, "--view", "category", "--format", "folded", "--out", folded}); code != 0 {
		t.Fatalf("folded exit code = %d", code)
	}
	if data, err := os.ReadFile(folded); err != nil || len(data) == 0 {
		t.Fatalf("folded = %v, %v", data, err)
	}
	jsonPath := filepath.Join(work, "profile.json")
	if code := run([]string{"profile", "--input", dir, "--format", "json", "--out", jsonPath}); code != 0 {
		t.Fatalf("json exit code = %d", code)
	}
	if data, err := os.ReadFile(jsonPath); err != nil || len(data) == 0 {
		t.Fatalf("json = %v, %v", data, err)
	}
}

func TestProfileCommandRejectsMissingRun(t *testing.T) {
	if code := run([]string{"profile", "--input", filepath.Join(t.TempDir(), "absent")}); code != 3 {
		t.Fatalf("exit code = %d, want 3", code)
	}
}

func TestProfileCommandBothStreamsDisabledReadsNothing(t *testing.T) {
	dir := writeProfileFixture(t)
	out := filepath.Join(t.TempDir(), "profile.json")
	if code := run([]string{"profile", "--input", dir, "--no-spans", "--no-device", "--format", "json", "--out", out}); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !containsAll(string(data), `"ops": 0`, `"total": 0`) {
		t.Fatalf("both streams disabled should read nothing: %s", data)
	}
}

func TestProfileCommandRejectsNonEvidenceFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"profile", "--input", path}); code != 3 {
		t.Fatalf("exit code = %d, want 3", code)
	}
}

func TestProfileCommandTruncatedEvidenceExitsNonZero(t *testing.T) {
	dir := t.TempDir()
	content := `{"schema":"cann.span.v1","run_id":"r","profile":"p","ts_ns":10,"start_ns":10,"end_ns":110,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":100,"span_id":"s1"}` + "\n" + `{"truncated":`
	if err := os.WriteFile(filepath.Join(dir, "spans.jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "profile.json")
	if code := run([]string{"profile", "--input", dir, "--format", "json", "--out", out}); code != 4 {
		t.Fatalf("exit code = %d, want 4 for incomplete evidence", code)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("partial profile should still be written: %v", err)
	}
}

func containsAll(haystack string, needles ...string) bool {
	for _, needle := range needles {
		found := false
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
