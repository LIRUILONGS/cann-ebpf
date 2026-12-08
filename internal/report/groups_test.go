package report

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestParseGroups(t *testing.T) {
	if got, err := ParseGroups(""); err != nil || got != nil {
		t.Fatalf("empty: got %v err %v", got, err)
	}
	got, err := ParseGroups(" Host , blocking,host ")
	if err != nil {
		t.Fatalf("valid list: %v", err)
	}
	if len(got) != 2 || got[0] != "host" || got[1] != "blocking" {
		t.Fatalf("normalisation/dedupe wrong: %v", got)
	}
	if _, err := ParseGroups("host,nope"); err == nil {
		t.Fatal("unknown group must be rejected")
	}
}

func TestHiddenSections(t *testing.T) {
	// blocking lives inside the host section, so selecting it must keep #host.
	if hidden := hiddenSections([]string{"blocking"}); groupContains(hidden, "host") {
		t.Fatalf("blocking must keep the host section visible: %v", hidden)
	}
	hidden := hiddenSections([]string{"device"})
	for _, must := range []string{"host", "memnet", "flame", "driver", "runtime", "guide"} {
		if !groupContains(hidden, must) {
			t.Errorf("hidden for device should include %q, got %v", must, hidden)
		}
	}
	if groupContains(hidden, "device") {
		t.Error("device must stay visible")
	}
	if groupStyle(nil) != "" {
		t.Error("no groups means no filter style")
	}
	if style := groupStyle([]string{"device"}); !strings.Contains(style, "section#host") ||
		!strings.Contains(style, "display:none") {
		t.Errorf("style does not hide host: %q", style)
	}
}

func TestFilterByGroupsKeepsViewsPayloads(t *testing.T) {
	d := Data{
		Spans:   []SpanPoint{{Function: "f"}},
		ViewsV2: ReportViewsV2{LoadLatency: LoadLatencyData{Status: ViewStatus{Available: true}}},
	}
	FilterByGroups(&d, []string{"views"})
	if len(d.Spans) != 0 {
		t.Fatal("views-only export should prune the per-span payload")
	}
	if !d.ViewsV2.LoadLatency.Status.Available {
		t.Fatal("views group must keep views_v2")
	}
	FilterByGroups(&d, []string{"device"})
	if d.ViewsV2.LoadLatency.Status.Available {
		t.Fatal("a device-only export should prune views_v2 it cannot render")
	}
}

func TestFilterByGroupsPrunesPayloads(t *testing.T) {	d := Data{
		Spans:      []SpanPoint{{Function: "aclrtSync"}},
		Flamegraph: &FlamegraphData{Status: FlamegraphStatus{Available: true}},
		Device:     &DeviceData{Available: true},
		OpsTrace:   &OpsTrace{},
		Metrics: &MetricsData{
			Available: true,
			Series: []MetricSeries{
				{ID: "a", Source: "dcmi"},
				{ID: "b", Source: "driver-ebpf"},
				{ID: "c", Source: "memnet-ebpf"},
				{ID: "d", Source: "proc"},
				{ID: "e", Source: "prometheus:orinfer"},
			},
			Stats: []MetricStat{{ID: "a", Source: "dcmi"}, {ID: "d", Source: "proc"}},
		},
	}

	FilterByGroups(&d, []string{"device"})
	if len(d.Spans) != 0 || d.Flamegraph != nil || d.OpsTrace != nil {
		t.Error("device export must drop spans, flame graph and op trace")
	}
	if d.Device == nil {
		t.Error("device export must keep the device payload")
	}
	if d.Metrics == nil || !d.Metrics.Available {
		t.Fatal("metrics should stay available for device")
	}
	if len(d.Metrics.Series) != 1 || d.Metrics.Series[0].ID != "a" {
		t.Errorf("series not filtered to dcmi: %+v", d.Metrics.Series)
	}
	if len(d.Metrics.Stats) != 1 || d.Metrics.Stats[0].ID != "a" {
		t.Errorf("stats not filtered with series: %+v", d.Metrics.Stats)
	}
	if len(d.Groups) != 1 || d.Groups[0] != "device" {
		t.Errorf("Groups not recorded: %v", d.Groups)
	}

	d2 := Data{Metrics: &MetricsData{Available: true, Series: []MetricSeries{
		{ID: "a", Source: "dcmi"}, {ID: "d", Source: "proc"}, {ID: "e", Source: "prometheus:orinfer"},
	}}}
	FilterByGroups(&d2, []string{"runtime"})
	ids := map[string]bool{}
	for _, s := range d2.Metrics.Series {
		ids[s.ID] = true
	}
	if ids["a"] || !ids["d"] || !ids["e"] {
		t.Errorf("runtime filter wrong: %v", ids)
	}

	d3 := Data{Spans: []SpanPoint{{Function: "x"}}}
	FilterByGroups(&d3, nil)
	if len(d3.Spans) != 1 {
		t.Error("empty group list must not prune anything")
	}
}

func groupContains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestSubmitCategoryControlsItsThreePanels(t *testing.T) {
	hidden := hiddenSections([]string{"submit"})
	for _, keep := range []string{"s-probestats", "s-memcpy", "s-doorbell"} {
		if groupContains(hidden, keep) {
			t.Errorf("%q must stay visible for the submit category: %v", keep, hidden)
		}
	}
	for _, gone := range []string{"host", "device", "flame", "memnet"} {
		if !groupContains(hidden, gone) {
			t.Errorf("%q should be hidden for the submit category", gone)
		}
	}

	// The three payloads are pruned together, so --groups device does not carry
	// probe counters or doorbell rows around.
	d := Data{
		ProbeStats:          []ProbeStatRow{{Function: "aclrtMemcpyAsync", Entries: 10}},
		MemcpyDirections:    []MemcpyDirectionRow{{Direction: "H2D", Count: 1}},
		DriverDoorbells:     []DriverDoorbellRow{{Metric: "doorbell"}},
		DriverDoorbellRatio: 2.8,
	}
	FilterByGroups(&d, []string{"device"})
	if d.ProbeStats != nil || d.MemcpyDirections != nil || d.DriverDoorbells != nil || d.DriverDoorbellRatio != 0 {
		t.Errorf("submit payloads not pruned: %+v", d)
	}
}

// TestEveryTemplateSectionIsRegistered pins the invariant that broke s-hccs:
// a section that exists in the template but is absent from allSectionIDs can
// never be hidden by a category filter, so it shows up in every export.
func TestEveryTemplateSectionIsRegistered(t *testing.T) {
	data, err := os.ReadFile("template.html")
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	re := regexp.MustCompile(`<section id="([a-z0-9-]+)"`)
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		id := m[1]
		seen[id] = true
		if !groupContains(allSectionIDs, id) {
			t.Errorf("template section %q is not in allSectionIDs, so no category can hide it", id)
		}
	}
	for _, id := range allSectionIDs {
		if !seen[id] {
			t.Errorf("allSectionIDs lists %q but the template has no such section", id)
		}
	}
}
