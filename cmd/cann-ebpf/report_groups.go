package main

import (
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"strings"

	"cann-ebpf/internal/report"
)

// printReportGroups prints the category taxonomy. It is the machine-readable
// counterpart of docs/OBSERVATION-CATEGORIES.md: operators pick ids from here.
func printReportGroups(w io.Writer) {
	fmt.Fprintln(w, "观测分类（--groups 可用）：")
	fmt.Fprintf(w, "  %-10s %-14s %-28s %s\n", "ID", "名称", "回答什么问题", "需要的数据")
	for _, g := range report.AllGroups {
		fmt.Fprintf(w, "  %-10s %-14s %-28s %s\n", g.ID, g.Title, g.Question, g.Needs)
	}
	fmt.Fprintln(w, "\n说明：ops 与 baseline 是独立命令（cann-ebpf ops / cann-ebpf baseline），")
	fmt.Fprintln(w, "      不在 report 里导出；这里列出是为了让分类完整。")
}

// splitEntry is one row of the split index.
type splitEntry struct {
	id    string
	title string
	file  string
	bytes int
}

// writeGroupSplit renders one HTML per category plus an index. Each file is the
// same document filtered to one category, so a chapter can be handed over
// without shipping the whole report.
func writeGroupSplit(dir string, data report.Data) int {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "report: split: mkdir %s: %v\n", dir, err)
		return 4
	}

	var done []splitEntry
	failed := false

	fmt.Fprintf(os.Stdout, "report split dir=%s\n", dir)
	for _, g := range report.AllGroups {
		if g.ID == "baseline" {
			// Produced by its own command; never fabricate an empty page.
			continue
		}
		if g.ID == "ops" && data.OpsTrace == nil {
			// No msprof trace in this run: skip the chapter instead of writing an
			// empty one. `report --msprof-trace ...` is what fills it.
			fmt.Printf("  %-10s %-14s %s\n", g.ID, g.Title, "skip（本次 run 无 msprof trace）")
			continue
		}
		d := cloneForGroups(data, []string{g.ID})
		html, err := report.Render(d)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: split %s: %v\n", g.ID, err)
			failed = true
			continue
		}
		name := g.ID + ".html"
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, html, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "report: split write %s: %v\n", path, err)
			failed = true
			continue
		}
		done = append(done, splitEntry{id: g.ID, title: g.Title, file: name, bytes: len(html)})
		fmt.Printf("  %-10s %-12s %8.1f KB  %s\n", g.ID, g.Title, float64(len(html))/1024, name)
	}

	indexPath := filepath.Join(dir, "index.html")
	if err := os.WriteFile(indexPath, renderSplitIndex(done), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "report: split index: %v\n", err)
		failed = true
	}
	fmt.Printf("  %-10s %-12s %8.1f KB  index.html\n", "index", "总览", 0.0)
	if failed {
		return 4
	}
	return 0
}

// cloneForGroups copies the pieces FilterByGroups mutates, so splitting does not
// leak one category's pruning into the next.
func cloneForGroups(d report.Data, groups []string) report.Data {
	c := d
	if d.Metrics != nil {
		m := *d.Metrics
		m.Series = append([]report.MetricSeries(nil), d.Metrics.Series...)
		m.Stats = append([]report.MetricStat(nil), d.Metrics.Stats...)
		c.Metrics = &m
	}
	report.FilterByGroups(&c, groups)
	return c
}

// renderSplitIndex is a small offline page that ties the per-category files
// together. It stays dependency-free like the reports themselves.
func renderSplitIndex(items []splitEntry) []byte {
	var b strings.Builder
	b.WriteString("<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">")
	b.WriteString("<title>CANN eBPF 报告分册</title><style>")
	b.WriteString(`body{margin:0;background:#050b14;color:#dbe7f8;font-family:"Microsoft YaHei",system-ui,sans-serif;font-size:14px}
.wrap{max-width:900px;margin:0 auto;padding:32px 24px}
h1{font-size:20px;margin:0 0 6px}
p.sub{color:#7890ae;font-size:12px;margin:0 0 20px}
a.card{display:flex;justify-content:space-between;align-items:center;padding:12px 14px;margin-bottom:8px;
 border:1px solid #243653;border-radius:9px;background:#081321;color:#dbe7f8;text-decoration:none}
a.card:hover{border-color:#4cc9f0;background:#0b1a2b}
.t{font-weight:600}
.id{color:#4cc9f0;font-family:ui-monospace,Consolas;font-size:11.5px;margin-left:8px}
.sz{color:#7890ae;font-size:11.5px}
.note{color:#7890ae;font-size:11.5px;margin-top:16px;line-height:1.7}`)
	b.WriteString("</style></head><body><div class=\"wrap\">")
	b.WriteString("<h1>CANN eBPF 报告分册</h1>")
	b.WriteString("<p class=\"sub\">每个分册只包含一个类别；未选中的章节在文件里保留但默认隐藏。</p>")
	for _, it := range items {
		fmt.Fprintf(&b,
			"<a class=\"card\" href=\"%s\"><span class=\"t\">%s<span class=\"id\">%s</span></span><span class=\"sz\">%.1f KB</span></a>\n",
			html.EscapeString(it.file), html.EscapeString(it.title), html.EscapeString(it.id), float64(it.bytes)/1024)
	}
	b.WriteString("<div class=\"note\">ops 与 baseline 由各自的命令产出：<code>cann-ebpf ops</code>、<code>cann-ebpf baseline</code>。</div>")
	b.WriteString("</div></body></html>")
	return []byte(b.String())
}
