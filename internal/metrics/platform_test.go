package metrics

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPlatformSourceReportsVersions(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "driver", "version.info"), "Version=25.2.1\nascendhal_version=7.35.23\n")
	writeFile(t, filepath.Join(root, "firmware", "version.info"), "Version=7.7.0.9.220\npackage_version=25.2.1\n")
	if err := os.MkdirAll(filepath.Join(root, "cann-9.2.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	procRoot := t.TempDir()
	writeFile(t, filepath.Join(procRoot, "sys", "kernel", "osrelease"), "5.10.0-136.test.aarch64\n")

	src := NewPlatformSource(root, procRoot, time.Minute, time.Second)
	points, warnings, err := src.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(points) != 1 {
		t.Fatalf("want 1 point, got %d", len(points))
	}
	labels := points[0].Labels
	want := map[string]string{
		"driver_version":    "25.2.1",
		"ascendhal_version": "7.35.23",
		"firmware_version":  "7.7.0.9.220",
		"cann_version":      "9.2.0",
		"kernel_release":    "5.10.0-136.test.aarch64",
	}
	for key, value := range want {
		if labels[key] != value {
			t.Errorf("label %s = %q, want %q", key, labels[key], value)
		}
	}
	if points[0].Name != "npu_platform_info" {
		t.Errorf("name = %q", points[0].Name)
	}
	if points[0].Device != "host" {
		t.Errorf("device = %q, want host", points[0].Device)
	}
}

// A missing install must yield no labels rather than empty-string versions, so
// downstream code can tell "unknown" from a real version.
func TestPlatformSourceOmitsMissingMetadata(t *testing.T) {
	src := NewPlatformSource(t.TempDir(), t.TempDir(), time.Minute, time.Second)
	points, warnings, err := src.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(points) == 0 {
		// Only the architecture label survives, so a point is still emitted.
		t.Fatalf("expected the arch-only point, got none (warnings=%v)", warnings)
	}
	for _, key := range []string{"driver_version", "firmware_version", "cann_version", "kernel_release"} {
		if _, ok := points[0].Labels[key]; ok {
			t.Errorf("label %s should be absent when the file is missing", key)
		}
	}
	if points[0].Labels["arch"] == "" {
		t.Error("arch label should always be present")
	}
}

func TestPlatformLabelsStripsSource(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "driver", "version.info"), "Version=1.2.3\n")
	labels := PlatformLabels(root, t.TempDir())
	if labels["driver_version"] != "1.2.3" {
		t.Fatalf("driver_version = %q", labels["driver_version"])
	}
	if _, ok := labels["source"]; ok {
		t.Fatal("source label should be stripped from the manifest copy")
	}
}
