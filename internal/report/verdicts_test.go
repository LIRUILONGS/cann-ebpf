package report

import (
	"strings"
	"testing"

	"cann-ebpf/internal/diagnose"
)

// The report used to render neither the diagnose conclusions nor the probe
// counters, so a reader saw charts with no statement of what they meant. These
// two panels are now part of Data; guard their presence and escaping.
func TestRenderIncludesVerdictsAndProbeStats(t *testing.T) {
	data := Data{
		Schema: SchemaV1,
		Title:  "t",
		Verdicts: []diagnose.Verdict{
			{
				Verdict:    "launch_storm",
				Reason:     `提交路径 21187 次/秒 <script>alert(1)</script>`,
				Confidence: 0.75,
				Evidence:   []string{"aclrtLaunchKernelWithHostArgs=1882751", "若采样问题则比例不会长期稳定"},
			},
		},
		ProbeStats: []ProbeStatRow{
			{Function: "aclrtLaunchKernelWithHostArgs", Category: "submit", Entries: 1882751, Emitted: 3, Rate: 21187},
		},
		ProbeStatsWindow: 89,
	}
	html, err := Render(data)
	if err != nil {
		t.Fatal(err)
	}
	text := string(html)
	for _, want := range []string{
		"s-verdicts",
		"s-probestats",
		`"verdicts":[`,
		`"probe_stats":[`,
		"launch_storm",
		"aclrtLaunchKernelWithHostArgs",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report missing %q", want)
		}
	}
	// The reason flows through esc(); a raw script tag must not survive.
	if strings.Contains(text, "<script>alert(1)</script>") {
		t.Error("verdict reason was not escaped")
	}
}

func TestRenderOmitsPanelsWhenEmpty(t *testing.T) {
	html, err := Render(Data{Schema: SchemaV1, Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	text := string(html)
	// The templates exist in the page JS, but no data should be emitted.
	if strings.Contains(text, `"verdicts":[{`) {
		t.Error("empty verdicts should not be serialized")
	}
	if strings.Contains(text, `"probe_stats":[{`) {
		t.Error("empty probe stats should not be serialized")
	}
}
