//go:build !linux

package metrics

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The stub must say "unavailable" with one status point per requested metric, so
// a platform that cannot attach a probe is never mistaken for a healthy one.
//
// This lives in a !linux file on purpose: on linux the real loader runs, the
// probes may genuinely attach, and asserting "every metric is unavailable"
// would be asserting that the real source is broken.
func TestNetStubReportsEveryMetricAsUnavailable(t *testing.T) {
	source := NewNetEBPFSource([]int{123}, 0, 0)
	points, warnings, err := source.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) == 0 {
		t.Fatal("expected an unavailable warning")
	}
	var sourceInfo, metrics int
	seen := make(map[string]bool)
	for _, point := range points {
		switch point.Name {
		case "npu_net_source_info":
			sourceInfo++
			if point.Labels["status"] != "unavailable" {
				t.Fatalf("source status=%q want unavailable", point.Labels["status"])
			}
			if !strings.Contains(point.Labels["note"], "non-linux stub") {
				t.Fatalf("source note=%q must explain that no probe can attach here", point.Labels["note"])
			}
		case "npu_net_metric_status":
			metrics++
			if point.Labels["status"] != "unavailable" {
				t.Fatalf("metric %s status=%q want unavailable", point.Labels["metric"], point.Labels["status"])
			}
			if strings.TrimSpace(point.Labels["reason"]) == "" {
				t.Fatalf("metric %s has no reason", point.Labels["metric"])
			}
			seen[point.Labels["metric"]] = true
		}
		if point.Source != netEBPFSourceName {
			t.Fatalf("point %s source=%q", point.Name, point.Source)
		}
		if point.Unit == "" {
			t.Fatalf("point %s has no unit", point.Name)
		}
		if err := point.Validate(); err != nil {
			// Timestamps are stamped by the collector; everything else must
			// already be schema-legal.
			if !strings.Contains(err.Error(), "mono_ns") && !strings.Contains(err.Error(), "wall_ns") {
				t.Fatalf("point %s does not validate: %v", point.Name, err)
			}
		}
	}
	if sourceInfo != 1 {
		t.Fatalf("npu_net_source_info points=%d want 1", sourceInfo)
	}
	if metrics != len(netRequestedMetrics) {
		t.Fatalf("metric status points=%d want %d", metrics, len(netRequestedMetrics))
	}
	for _, name := range netRequestedMetrics {
		if !seen[name] {
			t.Fatalf("missing status point for %s", name)
		}
	}
}

func TestNetStubHonorsCanceledContext(t *testing.T) {
	source := NewNetEBPFSource(nil, time.Second, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := source.Collect(ctx); err == nil {
		t.Fatal("expected context error")
	}
}
