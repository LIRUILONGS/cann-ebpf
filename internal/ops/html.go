package ops

import (
	"fmt"
	"html"
	"math"
	"sort"
	"strings"
)

// svgPalette keeps the charts consistent with the HTML report.
var svgPalette = []string{"#4cc9f0", "#ffb703", "#2ec4b6", "#ff6b6b", "#a78bfa", "#94a3b8"}

type barRow struct {
	Label string
	Value float64
	Text  string
}

// svgBars renders a horizontal bar chart. Pure SVG: the file works offline and
// needs no JavaScript bundle, which matters because this output leaves the
// machine it was produced on.
func svgBars(title, subtitle string, rows []barRow, color string) string {
	const (
		labelW = 320
		barW   = 520
		rowH   = 22
		padTop = 46
		height = 0 // computed
	)
	if len(rows) == 0 {
		return ""
	}
	max := 0.0
	for _, r := range rows {
		if r.Value > max {
			max = r.Value
		}
	}
	if max <= 0 {
		max = 1
	}
	h := padTop + len(rows)*rowH + 16
	var b strings.Builder
	fmt.Fprintf(&b, `<svg viewBox="0 0 %d %d" width="100%%" height="%d" role="img" aria-label="%s">`,
		labelW+barW+140, h, h, html.EscapeString(title))
	fmt.Fprintf(&b, `<text x="0" y="18" fill="#e6edf3" font-size="14" font-weight="600">%s</text>`, html.EscapeString(title))
	if subtitle != "" {
		fmt.Fprintf(&b, `<text x="0" y="36" fill="#8b949e" font-size="11">%s</text>`, html.EscapeString(subtitle))
	}
	for i, r := range rows {
		y := padTop + i*rowH
		w := int(math.Round(r.Value / max * barW))
		if w < 2 && r.Value > 0 {
			w = 2
		}
		fmt.Fprintf(&b, `<text x="0" y="%d" fill="#8b949e" font-size="11" text-anchor="start">%s</text>`,
			y+12, html.EscapeString(truncate(r.Label, 44)))
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="14" rx="3" fill="%s"/>`, labelW, y+2, w, color)
		txt := r.Text
		if txt == "" {
			txt = fmt.Sprintf("%.3g", r.Value)
		}
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#c9d1d9" font-size="10">%s</text>`,
			labelW+w+8, y+13, html.EscapeString(txt))
	}
	b.WriteString(`</svg>`)
	return b.String()
}

// svgBusyGap renders busy versus gap per thread: the gap share is the thing the
// op-level trace is being read for, so it is drawn as the contrasting segment.
func svgBusyGap(rows []ThreadRow) string {
	if len(rows) == 0 {
		return ""
	}
	const (
		labelW = 220
		barW   = 620
		rowH   = 24
		padTop = 52
	)
	h := padTop + len(rows)*rowH + 16
	var b strings.Builder
	fmt.Fprintf(&b, `<svg viewBox="0 0 %d %d" width="100%%" height="%d" role="img" aria-label="busy vs gap">`,
		labelW+barW+150, h, h)
	fmt.Fprintf(&b, `<text x="0" y="18" fill="#e6edf3" font-size="14" font-weight="600">%s</text>`, "线程 busy 与 gap（空转）")
	fmt.Fprintf(&b, `<text x="0" y="36" fill="#8b949e" font-size="11">%s</text>`,
		"gap = 同一线程内相邻事件之间的空隙之和；IDLE% 即 gap 占 span 的比例")
	// legend
	fmt.Fprintf(&b, `<rect x="0" y="42" width="10" height="10" rx="2" fill="#4cc9f0"/><text x="16" y="51" fill="#8b949e" font-size="10">busy</text>`)
	fmt.Fprintf(&b, `<rect x="60" y="42" width="10" height="10" rx="2" fill="#30363d"/><text x="76" y="51" fill="#8b949e" font-size="10">gap</text>`)
	for i, r := range rows {
		y := padTop + i*rowH
		span := r.SpanNS
		if span <= 0 {
			span = r.BusyNS + r.GapNS
		}
		if span <= 0 {
			continue
		}
		bw := int(math.Round(r.BusyNS / span * barW))
		gw := barW - bw
		if gw < 0 {
			gw = 0
		}
		fmt.Fprintf(&b, `<text x="0" y="%d" fill="#8b949e" font-size="11">%s</text>`,
			y+14, html.EscapeString(fmt.Sprintf("pid %d / tid %d", r.PID, r.TID)))
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="15" rx="3" fill="#4cc9f0"/>`, labelW, y+3, bw)
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="15" rx="3" fill="#30363d"/>`, labelW+bw, y+3, gw)
		fmt.Fprintf(&b, `<text x="%d" y="%d" fill="#c9d1d9" font-size="10">idle %.1f%% · events %d</text>`,
			labelW+barW+8, y+14, r.IdleRatio*100, r.Events)
	}
	b.WriteString(`</svg>`)
	return b.String()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// HTML renders the aggregate as a self-contained page: no scripts, no external
// assets, charts are inline SVG.
func (r Result) HTML() string {
	type ranked struct {
		row NameRow
	}
	byName := make([]NameRow, len(r.ByName))
	copy(byName, r.ByName)
	sort.Slice(byName, func(i, j int) bool { return byName[i].Count > byName[j].Count })

	perToken := make([]barRow, 0, 12)
	share := make([]barRow, 0, 12)
	for i, n := range byName {
		if i >= 12 {
			break
		}
		perToken = append(perToken, barRow{
			Label: n.Name,
			Value: n.PerToken,
			Text:  fmt.Sprintf("%.2f /token · %d 次", n.PerToken, n.Count),
		})
		share = append(share, barRow{
			Label: n.Name,
			Value: n.SharePct,
			Text:  fmt.Sprintf("%.2f%% · %.3f ms · %.2f ms/token", n.SharePct, n.SumDurMS, n.SumDurPerTokenNS/1e6),
		})
	}

	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">`)
	b.WriteString(`<meta name="viewport" content="width=device-width,initial-scale=1">`)
	b.WriteString(`<title>msprof op-level 聚合</title><style>
body{margin:0;padding:28px;background:#0d1117;color:#c9d1d9;font:13px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",Helvetica,Arial,sans-serif}
h1{font-size:18px;margin:0 0 4px;color:#e6edf3}
.sub{color:#8b949e;font-size:12px;margin-bottom:18px}
.card{background:#161b22;border:1px solid #21262d;border-radius:8px;padding:14px 16px;margin:0 0 16px}
table{border-collapse:collapse;width:100%;font-size:12px}
th,td{text-align:left;padding:5px 8px;border-bottom:1px solid #21262d}
th{color:#8b949e;font-weight:500}
td.num{text-align:right;font-variant-numeric:tabular-nums}
.kv{display:flex;gap:24px;flex-wrap:wrap;color:#8b949e;font-size:12px}
.kv b{color:#e6edf3;font-weight:600}
</style></head><body>`)

	fmt.Fprintf(&b, `<h1>msprof op-level 聚合</h1><div class="sub">%s</div>`,
		html.EscapeString(strings.Join(r.Files, ", ")))
	fmt.Fprintf(&b, `<div class="card"><div class="kv">`+
		`<span>事件总数 <b>%d</b></span><span>窗口 <b>%.3f s</b></span>`+
		`<span>tokens <b>%d</b></span><span>事件名 <b>%d</b></span>`+
		`</div></div>`, r.TotalEvents, r.WindowS, r.Tokens, len(r.ByName))

	if s := svgBars("每 token 调用次数", "Top 12 · 次数来自整段 trace，不依赖采样", perToken, "#4cc9f0"); s != "" {
		fmt.Fprintf(&b, `<div class="card">%s</div>`, s)
	}
	if s := svgBars("累计耗时占比", "cross-thread 相加，可能超过墙钟", share, "#ffb703"); s != "" {
		fmt.Fprintf(&b, `<div class="card">%s</div>`, s)
	}
	if s := svgBusyGap(r.ByThread); s != "" {
		fmt.Fprintf(&b, `<div class="card">%s</div>`, s)
	}

	b.WriteString(`<div class="card"><table><thead><tr><th>NAME</th><th class="num">COUNT</th>`)
	b.WriteString(`<th class="num">SUM_DUR(ms)</th><th class="num">PER_SEC</th><th class="num">PER_TOKEN</th>`)
	b.WriteString(`<th class="num">SUM_DUR/TOKEN(ms)</th><th class="num">SHARE%</th></tr></thead><tbody>`)
	for _, n := range byName {
		fmt.Fprintf(&b, `<tr><td>%s</td><td class="num">%d</td><td class="num">%.3f</td>`+
			`<td class="num">%.1f</td><td class="num">%.2f</td><td class="num">%.4f</td><td class="num">%.2f</td></tr>`,
			html.EscapeString(n.Name), n.Count, n.SumDurMS, n.PerSecond, n.PerToken, n.SumDurPerTokenNS/1e6, n.SharePct)
	}
	b.WriteString(`</tbody></table></div>`)

	b.WriteString(`<div class="card"><table><thead><tr><th>PID</th><th class="num">TID</th><th class="num">EVENTS</th>`)
	b.WriteString(`<th class="num">BUSY(ms)</th><th class="num">GAP(ms)</th><th class="num">SPAN(ms)</th><th class="num">IDLE%</th></tr></thead><tbody>`)
	for _, t := range r.ByThread {
		fmt.Fprintf(&b, `<tr><td>%d</td><td class="num">%d</td><td class="num">%d</td>`+
			`<td class="num">%.3f</td><td class="num">%.3f</td><td class="num">%.3f</td><td class="num">%.2f</td></tr>`,
			t.PID, t.TID, t.Events, t.BusyMS, t.GapMS, t.SpanMS, t.IdleRatio*100)
	}
	b.WriteString(`</tbody></table></div></body></html>`)
	return b.String()
}
