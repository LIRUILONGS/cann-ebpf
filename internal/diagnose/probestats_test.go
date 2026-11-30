package diagnose

import (
	"os"
	"path/filepath"
	"testing"
)

func writeProbeStats(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "probe_stats.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The production shape: 2.15M launches in 90s while spans recorded 2 of them.
func TestProbeStatsVerdictsFlagsLaunchStorm(t *testing.T) {
	rows := []ProbeStat{
		{Function: "aclrtLaunchKernelWithHostArgs", Category: "submit", Entries: 2_149_771, Emitted: 2},
		{Function: "rtsLaunchKernelWithHostArgs", Category: "submit", Entries: 2_132_811, Emitted: 2},
		{Function: "aclrtRecordEvent", Category: "event", Entries: 619_908},
	}
	verdicts := buildProbeStatsVerdicts(rows, 90*1e9)
	if len(verdicts) != 1 || verdicts[0].Verdict != "launch_storm" {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	if verdicts[0].Confidence <= 0 || len(verdicts[0].Evidence) == 0 {
		t.Fatal("verdict must carry confidence and evidence")
	}
}

// The two layers describe the same call; summing them would double the rate.
func TestProbeStatsVerdictsUseBusiestLayer(t *testing.T) {
	rows := []ProbeStat{
		{Function: "aclrtLaunchKernelWithHostArgs", Entries: 4_500_000},
		{Function: "rtsLaunchKernelWithHostArgs", Entries: 4_400_000},
	}
	if verdicts := buildProbeStatsVerdicts(rows, 90*1e9); len(verdicts) != 1 {
		t.Fatalf("want one verdict, got %+v", verdicts)
	}
}

func TestProbeStatsVerdictsQuietBelowThreshold(t *testing.T) {
	rows := []ProbeStat{{Function: "aclrtLaunchKernelWithHostArgs", Entries: 900}}
	if verdicts := buildProbeStatsVerdicts(rows, 90*1e9); len(verdicts) != 0 {
		t.Fatalf("unexpected verdicts: %+v", verdicts)
	}
}

func TestLoadProbeStatsReadsArtifact(t *testing.T) {
	dir := t.TempDir()
	writeProbeStats(t, dir, `{"schema":"cann.probe_stats.v1","rows":[{"function":"aclrtLaunchKernelWithHostArgs","category":"submit","entries":10}]}`)
	rows, ok := loadProbeStats(dir)
	if !ok || len(rows) != 1 || rows[0].Entries != 10 {
		t.Fatalf("rows = %+v ok=%v", rows, ok)
	}
}

func TestLoadProbeStatsIgnoresWrongSchema(t *testing.T) {
	dir := t.TempDir()
	writeProbeStats(t, dir, `{"schema":"other","rows":[]}`)
	if _, ok := loadProbeStats(dir); ok {
		t.Fatal("a foreign schema must not be accepted")
	}
}

func TestLoadProbeStatsMissingFileIsNotAnError(t *testing.T) {
	if _, ok := loadProbeStats(t.TempDir()); ok {
		t.Fatal("missing artifact should report absence, not invent data")
	}
}
