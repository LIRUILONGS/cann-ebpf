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

// printReportGroups prints the category taxonomy to stdout (terminal table).
func printReportGroups(w io.Writer) {
	fmt.Fprintln(w, "观测分类（--groups 可用）：")
	fmt.Fprintf(w, "  %-10s %-14s %-28s %s\n", "ID", "名称", "回答什么问题", "需要的数据")
	for _, g := range report.AllGroups {
		fmt.Fprintf(w, "  %-10s %-14s %-28s %s\n", g.ID, g.Title, g.Question, g.Needs)
	}
	fmt.Fprintln(w, "\n说明：baseline 是独立命令（cann-ebpf baseline），不在 report 里导出。")
	fmt.Fprintln(w, "导出列表本身：report --list-groups --groups-format md|json|csv --groups-out groups.md")
}

// withCSVBOM prepends a UTF-8 BOM. Excel on Chinese Windows decodes a BOM-less
// UTF-8 CSV as ANSI and shows mojibake; the BOM fixes that. It is applied only
// when writing a file, so programmatic consumers of RenderGroupsList stay clean.
func withCSVBOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b
	}
	return append([]byte{0xEF, 0xBB, 0xBF}, b...)
}

// exportOptions carries what every writer needs.
type exportOptions struct {
	formats []string // subset of html, md
	images  bool
	browser string
	name    string // file stem, e.g. "device" or the report name
}

// parseFormats validates a comma list of output formats.
func parseFormats(csv string) ([]string, error) {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return []string{"html"}, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range strings.Split(csv, ",") {
		f := strings.ToLower(strings.TrimSpace(raw))
		if f == "" {
			continue
		}
		switch f {
		case "html", "md", "pdf":
		default:
			return nil, fmt.Errorf("unknown format %q (want html, md, pdf or a combination)", f)
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return []string{"html"}, nil
	}
	return out, nil
}

func hasFormat(formats []string, want string) bool {
	for _, f := range formats {
		if f == want {
			return true
		}
	}
	return false
}

// writeOneDocument writes the requested formats for one document into dir.
// Markdown optionally embeds a full-page PNG of the same document; if no browser
// is available the Markdown still gets written and says why there is no picture.
func writeOneDocument(dir, stem string, d report.Data, opts exportOptions) (written []string, failed bool) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "report: mkdir %s: %v\n", dir, err)
		return nil, true
	}

	htmlPath := filepath.Join(dir, stem+".html")
	var htmlDoc []byte
	if hasFormat(opts.formats, "html") {
		doc, err := report.Render(d)
		if err != nil {
			fmt.Fprintf(os.Stderr, "report: render html %s: %v\n", stem, err)
			failed = true
		} else if err := os.WriteFile(htmlPath, doc, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "report: write %s: %v\n", htmlPath, err)
			failed = true
		} else {
			htmlDoc = doc
			written = append(written, htmlPath)
		}
	}

	// PDF is the HTML printed by a browser, so it needs the HTML bytes even when
	// the caller asked for pdf only.
	if hasFormat(opts.formats, "pdf") {
		if len(htmlDoc) == 0 {
			if doc, err := report.Render(d); err == nil {
				htmlDoc = doc
			}
		}
		if len(htmlDoc) > 0 {
			pdfPath := filepath.Join(dir, stem+".pdf")
			res, err := report.RenderPDF(htmlDoc, pdfPath, report.PDFOptions{BrowserPath: opts.browser})
			switch {
			case err != nil:
				fmt.Fprintf(os.Stderr, "report: pdf %s: %v\n", stem, err)
				failed = true
			case !res.Available:
				fmt.Fprintf(os.Stderr, "report: pdf %s: %s\n", stem, res.Reason)
			default:
				written = append(written, res.Path)
			}
		}
	}

	if !hasFormat(opts.formats, "md") {
		return written, failed
	}

	asset := report.AssetRef{}
	if opts.images {
		if len(htmlDoc) == 0 {
			// Markdown-only request: render an in-memory HTML just for the picture.
			if doc, err := report.Render(d); err == nil {
				htmlDoc = doc
			}
		}
		if len(htmlDoc) > 0 {
			assetDir := filepath.Join(dir, "assets")
			res, err := report.RenderChartImages(htmlDoc, assetDir, report.ImageOptions{
				BrowserPath: opts.browser,
				Name:        stem,
			})
			switch {
			case err != nil:
				fmt.Fprintf(os.Stderr, "report: images %s: %v\n", stem, err)
				asset = report.AssetRef{Reason: err.Error()}
			case !res.Available:
				asset = report.AssetRef{Reason: res.Reason}
				fmt.Fprintf(os.Stderr, "report: images %s: %s\n", stem, res.Reason)
			default:
				for _, img := range res.Images {
					written = append(written, img.Path)
					asset = report.AssetRef{Path: "assets/" + img.Name, OK: true}
				}
			}
		}
	}

	md, err := report.RenderMarkdownWithAsset(d, asset)
	if err != nil {
		fmt.Fprintf(os.Stderr, "report: render md %s: %v\n", stem, err)
		return written, true
	}
	mdPath := filepath.Join(dir, stem+".md")
	if err := os.WriteFile(mdPath, md, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "report: write %s: %v\n", mdPath, err)
		return written, true
	}
	return append(written, mdPath), failed
}

// splitEntry is one row of the split index.
type splitEntry struct {
	id    string
	title string
	files []string
}

// writeGroupSplit renders one chapter per category plus an index.
func writeGroupSplit(dir string, data report.Data, opts exportOptions) int {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "report: split: mkdir %s: %v\n", dir, err)
		return 4
	}

	var done []splitEntry
	failed := false

	fmt.Fprintf(os.Stdout, "report split dir=%s formats=%s\n", dir, strings.Join(opts.formats, ","))
	for _, g := range report.AllGroups {
		if g.ID == "baseline" {
			continue // produced by its own command
		}
		if g.ID == "ops" && data.OpsTrace == nil {
			fmt.Printf("  %-10s %-14s %s\n", g.ID, g.Title, "skip（本次 run 无 msprof trace）")
			continue
		}
		d := cloneForGroups(data, []string{g.ID})
		o := opts
		o.name = g.ID
		files, bad := writeOneDocument(dir, g.ID, d, o)
		if bad {
			failed = true
		}
		if len(files) == 0 {
			continue
		}
		var names []string
		for _, f := range files {
			rel, relErr := filepath.Rel(dir, f)
			if relErr != nil {
				rel = f
			}
			names = append(names, filepath.ToSlash(rel))
		}
		done = append(done, splitEntry{id: g.ID, title: g.Title, files: names})
		fmt.Printf("  %-10s %-14s %s\n", g.ID, g.Title, strings.Join(names, ", "))
	}

	indexPath := filepath.Join(dir, "index.html")
	if err := os.WriteFile(indexPath, renderSplitIndex(done), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "report: split index: %v\n", err)
		failed = true
	}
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

// renderSplitIndex is a small offline page that ties the chapters together.
func renderSplitIndex(items []splitEntry) []byte {
	var b strings.Builder
	b.WriteString("<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">")
	b.WriteString("<title>CANN eBPF 报告分册</title><style>")
	b.WriteString(`body{margin:0;background:#050b14;color:#dbe7f8;font-family:"Microsoft YaHei",system-ui,sans-serif;font-size:14px}
.wrap{max-width:900px;margin:0 auto;padding:32px 24px}
h1{font-size:20px;margin:0 0 6px}
p.sub{color:#7890ae;font-size:12px;margin:0 0 20px}
.card{padding:12px 14px;margin-bottom:8px;border:1px solid #243653;border-radius:9px;background:#081321}
.card .t{font-weight:600}
.card .id{color:#4cc9f0;font-family:ui-monospace,Consolas;font-size:11.5px;margin-left:8px}
.links{margin-top:6px;font-size:12px}
.links a{color:#4cc9f0;text-decoration:none;margin-right:14px}
.links a:hover{text-decoration:underline}
.note{color:#7890ae;font-size:11.5px;margin-top:16px;line-height:1.7}`)
	b.WriteString("</style></head><body><div class=\"wrap\">")
	b.WriteString("<h1>CANN eBPF 报告分册</h1>")
	b.WriteString("<p class=\"sub\">每个分册只包含一个类别；未选中的章节在 HTML 里保留但默认隐藏。</p>")
	for _, it := range items {
		fmt.Fprintf(&b, "<div class=\"card\"><span class=\"t\">%s</span><span class=\"id\">%s</span><div class=\"links\">",
			html.EscapeString(it.title), html.EscapeString(it.id))
		for _, f := range it.files {
			fmt.Fprintf(&b, "<a href=\"%s\">%s</a>", html.EscapeString(f), html.EscapeString(f))
		}
		b.WriteString("</div></div>\n")
	}
	b.WriteString("<div class=\"note\">机器基线由 <code>cann-ebpf baseline</code> 单独产出。</div>")
	b.WriteString("</div></body></html>")
	return []byte(b.String())
}
