package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cann-ebpf/internal/runlog"
)

func writeProfileFixtureRun(t *testing.T, withSpans bool) string {
	t.Helper()
	dir := t.TempDir()
	if withSpans {
		spans := `{"schema":"cann.span.v1","run_id":"run-1","profile":"p","ts_ns":10,"start_ns":10,"end_ns":110,"pid":1,"tid":2,"tgid":1,"function":"aclrtSynchronizeStream","category":"sync","duration_ns":100,"span_id":"s1"}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "spans.jsonl"), []byte(spans), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	manifest := runlog.Manifest{
		Schema:      runlog.ManifestSchemaV1,
		RunID:       "run-1",
		ToolVersion: "cann-ebpf/test",
		Status:      runlog.ManifestStatusComplete,
		Profile:     "p",
		TargetPIDs:  []int{1},
		StartedAt:   time.Now().Add(-time.Minute),
		EndedAt:     timePtr(time.Now()),
		Warnings:    []string{},
		Segments:    []runlog.SegmentRef{},
		Artifacts:   []runlog.ArtifactRef{},
		Libraries:   []runlog.LibraryRef{},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func timePtr(t time.Time) *time.Time { return &t }

func TestGenerateAttachProfileWritesArtifact(t *testing.T) {
	dir := writeProfileFixtureRun(t, true)
	summary, err := generateAttachProfile(dir)
	if err != nil {
		t.Fatalf("generateAttachProfile: %v", err)
	}
	if summary == nil || summary.Bytes == 0 || summary.Ops != 1 || summary.Total != 100 {
		t.Fatalf("summary = %+v", summary)
	}
	profilePath := filepath.Join(dir, "profile.json")
	raw, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Schema string `json:"schema"`
		Ops    int64  `json:"ops"`
		Total  int64  `json:"total"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Schema != "cann.profile.v1" || decoded.Ops != 1 || decoded.Total != 100 {
		t.Fatalf("profile.json = %+v", decoded)
	}

	manifestRaw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest runlog.Manifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, artifact := range manifest.Artifacts {
		if artifact.Kind == "profile_json" {
			found = true
			if artifact.SHA256 != summary.SHA256 || artifact.Bytes != summary.Bytes {
				t.Fatalf("artifact = %+v, summary = %+v", artifact, summary)
			}
		}
	}
	if !found {
		t.Fatalf("manifest artifacts = %+v, want profile_json", manifest.Artifacts)
	}
	if manifest.Status != runlog.ManifestStatusComplete {
		t.Fatalf("manifest status changed: %s", manifest.Status)
	}
	// The manifest update must be idempotent: a second call replaces, not appends.
	if _, err := generateAttachProfile(dir); err != nil {
		t.Fatal(err)
	}
	manifestRaw, err = os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, artifact := range manifest.Artifacts {
		if artifact.Kind == "profile_json" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("profile_json artifacts = %d, want 1", count)
	}
}

func TestGenerateAttachProfileSkipsRunWithoutSpans(t *testing.T) {
	dir := writeProfileFixtureRun(t, false)
	summary, err := generateAttachProfile(dir)
	if err != nil || summary != nil {
		t.Fatalf("summary = %+v, err = %v; want nil,nil", summary, err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "profile.json")); !os.IsNotExist(statErr) {
		t.Fatal("profile.json must not be written without spans")
	}
}
