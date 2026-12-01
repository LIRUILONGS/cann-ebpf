//go:build !linux

package metrics

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The stub must announce itself rather than emit zeros. On a healthy 910B2 host
// several of these counters are legitimately 0 (devmm page allocation at steady
// state), so a silent stub and a real "no allocation" would be indistinguishable.
func TestMemNetStubReportsEveryMetricAsUnavailable(t *testing.T) {
	source := NewMemNetEBPFSource([]int{123}, 0, 0)
	if source.Name() != memNetSourceName {
		t.Fatalf("Name=%q want %q", source.Name(), memNetSourceName)
	}
	if source.Interval() != time.Second || source.Timeout() != 3*time.Second {
		t.Fatalf("defaults interval=%v timeout=%v", source.Interval(), source.Timeout())
	}

	points, warnings, err := source.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) == 0 {
		t.Fatal("expected an unavailable warning")
	}

	var sourceInfo int
	seen := make(map[string]bool)
	for _, point := range points {
		switch point.Name {
		case "npu_memnet_source_info":
			sourceInfo++
			if point.Labels["status"] != "unavailable" {
				t.Fatalf("source status=%q want unavailable", point.Labels["status"])
			}
			if !strings.Contains(point.Labels["note"], "never ran") {
				t.Fatalf("note=%q must say zero means the probe never ran", point.Labels["note"])
			}
			if point.Labels["probes_attached"] != "0" {
				t.Fatalf("probes_attached=%q want 0", point.Labels["probes_attached"])
			}
		case "npu_memnet_metric_status":
			if point.Labels["status"] != "unavailable" {
				t.Fatalf("metric %s status=%q", point.Labels["metric"], point.Labels["status"])
			}
			if strings.TrimSpace(point.Labels["reason"]) == "" {
				t.Fatalf("metric %s has no reason", point.Labels["metric"])
			}
			seen[point.Labels["metric"]] = true
		}
		if point.Source != memNetSourceName {
			t.Fatalf("point %s source=%q", point.Name, point.Source)
		}
		if point.Unit == "" {
			t.Fatalf("point %s has no unit", point.Name)
		}
		if err := point.Validate(); err != nil {
			if !strings.Contains(err.Error(), "mono_ns") && !strings.Contains(err.Error(), "wall_ns") {
				t.Fatalf("point %s does not validate: %v", point.Name, err)
			}
		}
	}
	if sourceInfo != 1 {
		t.Fatalf("npu_memnet_source_info points=%d want 1", sourceInfo)
	}
	for _, name := range memNetRequestedMetrics {
		if !seen[name] {
			t.Fatalf("missing status point for %s", name)
		}
	}
	// Every catalogued metric reports status; none is silently dropped.
	if len(seen) != len(memNetRequestedMetrics) {
		t.Fatalf("status points=%d want %d", len(seen), len(memNetRequestedMetrics))
	}
}

// A canceled context is an error, never a partial "all zero" result.
func TestMemNetStubHonorsCanceledContext(t *testing.T) {
	source := NewMemNetEBPFSource(nil, time.Second, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	points, _, err := source.Collect(ctx)
	if err == nil {
		t.Fatalf("expected context error, got %d points", len(points))
	}
}

func TestMemNetStubCloseIsNoop(t *testing.T) {
	source := NewMemNetEBPFSource(nil, time.Second, time.Second)
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}
