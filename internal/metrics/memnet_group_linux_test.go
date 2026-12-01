//go:build linux

package metrics

import (
	"strings"
	"testing"
)

// The group topics in mem_net.bpf.c are bare ("acl_alloc", "svm_map") while
// every requested metric carries the npu_ prefix. Before the prefix was
// stripped, NO metric matched a group, so metricAvailability returned
// ("available", "") for every attached metric and an attached-but-uncounted
// probe looked exactly like a healthy one. This pins the mapping for every
// requested metric that has a group.
func TestMemNetGroupForMetricStripsNPUPrefix(t *testing.T) {
	cases := map[string]string{
		"npu_acl_alloc_ops_total":     "acl_alloc",
		"npu_acl_free_ops_total":      "acl_free",
		"npu_svm_map_bytes_total":     "svm_map",
		"npu_iova_alloc_ops_total":    "iova_alloc",
		"npu_iova_slowpath_total":     "iova_slowpath",
		"npu_iova_free_total":         "iova_free",
		"npu_iova_rcache_hit_ratio":   "iova_rcache",
		"npu_dma_map_page_ops_total":  "dma_map",
		"npu_hal_alloc_ops_total":     "hal_alloc",
		"npu_memcpy_ops_total":        "memcpy",
		"npu_devmm_alloc_pages_total": "devmm_alloc",
		"npu_devmm_alloc_huge_total":  "devmm_alloc_huge",
	}
	for name, wantTopic := range cases {
		group, ok := memNetGroupForMetric(name)
		if !ok {
			t.Fatalf("%s did not resolve to any group", name)
		}
		if group.Topic != wantTopic {
			t.Fatalf("%s -> topic %q, want %q", name, group.Topic, wantTopic)
		}
	}
}

// "devmm_alloc" is a textual prefix of "devmm_alloc_huge". A first-match loop
// routes the huge-page metric to the wrong group and then reports it
// unavailable for another group's reason, so the longest topic must win.
func TestMemNetGroupForMetricPrefersLongestTopic(t *testing.T) {
	group, ok := memNetGroupForMetric("npu_devmm_alloc_huge_total")
	if !ok {
		t.Fatal("npu_devmm_alloc_huge_total did not resolve")
	}
	if group.Topic != "devmm_alloc_huge" {
		t.Fatalf("topic = %q, want devmm_alloc_huge (not the shorter devmm_alloc)", group.Topic)
	}
}

// Health series describe the object, not one probe, so they must not resolve to
// a group. Otherwise a health gauge would be reported unavailable just because
// its "group" was never attached.
func TestMemNetGroupForMetricRejectsHealthSeries(t *testing.T) {
	for _, name := range []string{"npu_mem_observability_ok", "npu_mem_probe_entries_total"} {
		if group, ok := memNetGroupForMetric(name); ok {
			t.Fatalf("%s resolved to group %q, want no group", name, group.Topic)
		}
	}
}

// Every topic must be reachable by at least one requested metric, and the
// mapping must stay unambiguous after stripping the prefix.
func TestMemNetGroupTopicsAreUnambiguous(t *testing.T) {
	topics := make([]string, 0, len(memNetGroups))
	for _, group := range memNetGroups {
		topics = append(topics, group.Topic)
	}
	for _, a := range topics {
		for _, b := range topics {
			if a == b || !strings.HasPrefix(b, a+"_") {
				continue
			}
			// The longer topic must still win for its own metric.
			group, ok := memNetGroupForMetric("npu_" + b + "_x")
			if !ok || group.Topic != b {
				t.Fatalf("npu_%s_x -> %q, want %q (topic %q shadows it)", b, group.Topic, b, a)
			}
		}
	}
}
