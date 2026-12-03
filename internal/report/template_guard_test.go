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
	data, err := os.ReadFile("template.html")
	if err != nil {
		t.Fatalf("read template: %v", err)
	}
	blocks := scriptRE.FindAllStringSubmatch(string(data), -1)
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
