package report

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The presentation layer is one 1.1 MB template with no JavaScript tests. These
// tests are the cheap half of that gap: syntax-check the inline scripts and
// assert the renderer leaves no placeholder behind. They are not a substitute for
// per-chart visual regression, but they catch the failures that used to reach the
// browser (a stray syntax error kills every chart, not one).

// scriptRE captures the body of every inline <script> block.
var scriptRE = regexp.MustCompile(`(?s)<script[^>]*>(.*?)</script>`)

func TestInlineScriptsParse(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; JS syntax check skipped (CI runs it when node is present)")
	}
	rendered, renderErr := Render(markdownFullData())
	if renderErr != nil {
		t.Fatalf("render: %v", renderErr)
	}
	blocks := scriptRE.FindAllStringSubmatch(string(rendered), -1)
	if len(blocks) == 0 {
		t.Fatal("template has no inline script block")
	}
	dir := t.TempDir()
	for i, b := range blocks {
		body := b[1]
		if strings.TrimSpace(body) == "" {
			continue
		}
		path := filepath.Join(dir, "block"+strconv.Itoa(i)+".js")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write block %d: %v", i, err)
		}
		out, runErr := exec.Command(node, "--check", path).CombinedOutput()
		if runErr != nil {
			t.Errorf("inline script block %d does not parse: %v\n%s", i, runErr, firstLines(string(out), 12))
		}
	}
}

// TestRenderLeavesNoPlaceholders guards the strings.ReplaceAll assembly: a typo
// in a placeholder name silently ships the literal token to the browser.
func TestRenderLeavesNoPlaceholders(t *testing.T) {
	out, err := Render(markdownFullData())
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	doc := string(out)
	for _, marker := range []string{"__DATA__", "__TITLE__", "__BODY_CLASS__"} {
		if strings.Contains(doc, marker) {
			t.Errorf("rendered document still contains %s", marker)
		}
	}
	// The payload is the only place these may appear, and it must be valid JSON
	// embedded in one assignment.
	if !strings.Contains(doc, "const DATA = ") {
		t.Error("rendered document has no data assignment")
	}
}

// TestRenderersAgreeOnRowCaps is the concrete case of "same metric, three
// opinions": HTML defaulted to --top 15 while the Markdown table capped at 20.
func TestRenderersAgreeOnRowCaps(t *testing.T) {
	if mdkFunctionLimit != DefaultTopN {
		t.Errorf("markdown function cap %d != HTML --top default %d", mdkFunctionLimit, DefaultTopN)
	}
	if mdkStackTopLimit != DefaultStackTopN || mdkOpsTopLimit != DefaultOpsTopN {
		t.Errorf("markdown caps drifted from limits.go: stack=%d ops=%d", mdkStackTopLimit, mdkOpsTopLimit)
	}
	if DefaultTopN <= 0 {
		t.Errorf("DefaultTopN must be positive, got %d", DefaultTopN)
	}
}

// TestTemplateStaysEditable pins the split that makes the presentation layer
// reviewable: the vendored ECharts library lives in assets/echarts.min.js, so
// template.html must stay small. It was 1.2 MB before the split.
func TestTemplateStaysEditable(t *testing.T) {
	info, err := os.Stat("template.html")
	if err != nil {
		t.Fatalf("stat template: %v", err)
	}
	const budget = 400 * 1024
	if info.Size() > budget {
		t.Errorf("template.html is %d bytes, over the %d budget; vendored libraries belong in assets/",
			info.Size(), budget)
	}
	asset, err := os.Stat(filepath.Join("assets", "echarts.min.js"))
	if err != nil {
		t.Fatalf("echarts asset missing: %v", err)
	}
	if asset.Size() < 500*1024 {
		t.Errorf("echarts asset is only %d bytes; the library looks truncated", asset.Size())
	}

	// And the rendered document must still carry the library, otherwise the
	// report opens with every chart blank.
	rendered, err := Render(markdownFullData())
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if len(rendered) < 900*1024 {
		t.Errorf("rendered report is only %d bytes; the chart library did not make it in", len(rendered))
	}
	if strings.Contains(string(rendered), "__ECHARTS_JS__") {
		t.Error("rendered report still contains the ECharts placeholder")
	}
}

// TestEveryChartContainerIsWired is the closest thing to a per-chart regression
// that does not need a browser: a chart container without an id, or an id the
// JavaScript never references, is a chart that silently renders nothing. The
// report has ~68 charts and no visual diff, so this catches the rename/typo class
// of failure across all of them at once.
// TestEveryViewHasAChartRenderer guards the "card that only says available but
// draws nothing" regression: every views_v2 key must have a v2Option branch, so
// an available view renders a chart instead of falling back to summary text.
func TestEveryViewHasAChartRenderer(t *testing.T) {
	data, err := os.ReadFile("template.html")
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	doc := string(data)
	keys := []string{
		"load_latency", "critical_path", "summed_delay", "slack_cdf", "off_cpu",
		"operator_treemap", "roofline", "ab_diff", "change_point", "service_topology",
	}
	for _, key := range keys {
		if !strings.Contains(doc, `key === "`+key+`"`) {
			t.Errorf("view %s has no chart branch in v2Option; it would render as text only", key)
		}
	}
}

func TestViewsSectionChartsDeferredUntilVisible(t *testing.T) {
	data, err := os.ReadFile("template.html")
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	doc := string(data)
	if !strings.Contains(doc, "requestAnimationFrame") {
		t.Error("views charts must be initialised after the section becomes visible (requestAnimationFrame missing)")
	}
	if !strings.Contains(doc, `section.style.display = hasAvailable`) {
		t.Error("views section visibility must be decided before chart init")
	}
}

func TestEveryChartContainerIsWired(t *testing.T) {
	data, err := os.ReadFile("template.html")
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	doc := string(data)
	containers := regexp.MustCompile(`<div class="chart"([^>]*)>`).FindAllStringSubmatch(doc, -1)
	if len(containers) == 0 {
		t.Fatal("template has no chart container")
	}
	idRE := regexp.MustCompile(`id="([^"]+)"`)
	for _, c := range containers {
		m := idRE.FindStringSubmatch(c[1])
		if m == nil {
			t.Errorf("chart container without id: %s — it would render nothing and nothing would notice",
				strings.TrimSpace(c[1]))
			continue
		}
		id := m[1]
		// The id must be used by the script, either through $("#id") or as the
		// target passed to panelChart("id").
		if !strings.Contains(doc, `"#`+id+`"`) && !strings.Contains(doc, `'#`+id+`'`) &&
			!strings.Contains(doc, `panelChart("`+id+`"`) {
			t.Errorf("chart container %q is never referenced by the script", id)
		}
	}
}
