package report

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"strings"
)

//go:embed template.html
var templateHTML string

// The ECharts library lives in its own embedded asset instead of inline in the
// template. It is 1 MB of vendored minified code that nobody edits; keeping it
// out of template.html leaves a ~165 KB file that a human can actually navigate.
//
//go:embed assets/echarts.min.js
var echartsJS string

// Render returns a self-contained HTML document. The JSON payload is embedded
// directly, so the file works offline and can be copied as one artifact.
func Render(data Data) ([]byte, error) {
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("marshal report data: %w", err)
	}
	// Keep a literal </script> inside a string from terminating the script
	// element. JSON string escaping makes this reversible by the browser.
	payloadText := strings.ReplaceAll(string(payload), "</", "<\\/")
	title := strings.TrimSpace(data.Title)
	if title == "" {
		title = "CANN eBPF 性能报告"
	}
	bodyClass := ""
	if data.Metrics != nil && data.Metrics.Available && data.Summary.Spans == 0 {
		bodyClass = "metrics-only"
	}
	out := strings.ReplaceAll(templateHTML, "__TITLE__", html.EscapeString(title))
	out = strings.ReplaceAll(out, "__BODY_CLASS__", bodyClass)
	out = strings.ReplaceAll(out, "__ECHARTS_JS__", echartsJS)
	out = strings.ReplaceAll(out, "__DATA__", payloadText)
	// A category export is the same document with the other sections hidden, so
	// a reader can still unhide a section without regenerating anything.
	if style := groupStyle(data.Groups); style != "" {
		out = strings.Replace(out, "</head>", style+"</head>", 1)
	}
	return []byte(out), nil
}
