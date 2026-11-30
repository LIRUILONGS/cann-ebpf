package analyze

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeRun(t *testing.T, dir, manifest, probeStats string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "probe_stats.json"), []byte(probeStats), 0o600); err != nil {
		t.Fatal(err)
	}
}

func manifestFor(t *testing.T, seconds int) string {
	t.Helper()
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Duration(seconds) * time.Second)
	// Manifest timestamps are RFC3339 as written by runlog.
	return fmt.Sprintf(`{"started_at":%q,"ended_at":%q}`,
		start.Format(time.RFC3339), end.Format(time.RFC3339))
}

// aclrt* and rts* are layered wrappers of the same call; summing them would
// double the reported rate.
func TestLoadSnapshotUsesBusiestLaunchLayer(t *testing.T) {
	dir := t.TempDir()
	writeRun(t, dir, manifestFor(t, 60), `{"schema":"cann.probe_stats.v1","rows":[
		{"function":"aclrtLaunchKernelWithHostArgs","entries":600000},
		{"function":"rtsLaunchKernelWithHostArgs","entries":599000},
		{"function":"HcclAllGather","entries":60000}
	]}`)
	snap, err := LoadSnapshot("base", dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := snap.LaunchPerSecond, 10000.0; got < want-1 || got > want+1 {
		t.Fatalf("launch/s = %v, want ~%v", got, want)
	}
	if got, want := snap.CollectivePerSecond, 1000.0; got < want-1 || got > want+1 {
		t.Fatalf("collective/s = %v, want ~%v", got, want)
	}
}

func TestLoadSnapshotRequiresProbeStats(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifestFor(t, 60)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSnapshot("old", dir); err == nil {
		t.Fatal("a run without probe_stats must not be silently comparable")
	}
}

func TestLoadSnapshotRequiresWindow(t *testing.T) {
	dir := t.TempDir()
	writeRun(t, dir, `{}`, `{"schema":"cann.probe_stats.v1","rows":[]}`)
	if _, err := LoadSnapshot("x", dir); err == nil {
		t.Fatal("unknown window must be an error")
	}
}

func TestAttachTokensComputesThroughput(t *testing.T) {
	dir := t.TempDir()
	body := `{"name":"orinfer_generated_tokens_total","value":1000}
{"name":"orinfer_generated_tokens_total","value":7000}
`
	if err := os.WriteFile(filepath.Join(dir, "metrics.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	snap := Snapshot{DurationS: 60, LaunchPerSecond: 100}
	if err := snap.AttachTokens(dir); err != nil {
		t.Fatal(err)
	}
	if snap.TokensPerSecond != 100 {
		t.Fatalf("tokens/s = %v, want 100", snap.TokensPerSecond)
	}
	if snap.TokensPerLaunch != 1 {
		t.Fatalf("tokens per launch = %v, want 1", snap.TokensPerLaunch)
	}
}

func TestCompareMarksDirectionOfChange(t *testing.T) {
	base := Snapshot{DurationS: 60, LaunchPerSecond: 21000, ChurnPerSecond: 500}
	cand := Snapshot{DurationS: 60, LaunchPerSecond: 9000, ChurnPerSecond: 100}
	rows := Compare(base, cand)
	if len(rows) == 0 {
		t.Fatal("no rows")
	}
	for _, row := range rows {
		if row.Metric == "launch/s" {
			if row.Ratio > 1 {
				t.Fatalf("a cheaper submission path must show a ratio below 1, got %v", row.Ratio)
			}
			if !row.LowerIsBetter {
				t.Fatal("launch rate must be marked lower-is-better")
			}
		}
	}
}
