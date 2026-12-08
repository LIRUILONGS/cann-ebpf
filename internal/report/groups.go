package report

import (
	"fmt"
	"sort"
	"strings"
)

// Group is one export category. Categories are a *view* split: they decide
// which sections of the single-file report are shown and which heavy payloads
// are embedded. They never change the raw evidence files.
type Group struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Question string `json:"question"`
	Needs    string `json:"needs"`
}

// AllGroups is the canonical taxonomy. Keep it in sync with
// docs/OBSERVATION-CATEGORIES.md; the section mapping lives in groupSections.
var AllGroups = []Group{
	{ID: "verdicts", Title: "判定与证据", Question: "结论是什么、依据哪些数值", Needs: "spans/metrics/probe_stats"},
	{ID: "host", Title: "主机侧 CANN 调用", Question: "调 CANN 时哪一层慢、慢多少", Needs: "spans.jsonl"},
	{ID: "blocking", Title: "阻塞与调度", Question: "线程在跑还是在等、等锁还是等别的", Needs: "spans + offcpu/futex"},
	{ID: "submit", Title: "提交路径", Question: "一次请求调了多少次、数据往哪流、驱动放大多少", Needs: "probe_stats + span 参数 + 门铃计数"},
	{ID: "stacks", Title: "内核栈", Question: "CPU 卡在内核哪条路径", Needs: "stacks.folded"},
	{ID: "device", Title: "设备与链路", Question: "卡健康吗、8 卡链路通不通", Needs: "DCMI / npu-smi"},
	{ID: "driver", Title: "驱动层", Question: "命令在驱动里排了多久", Needs: "driver-ebpf 指标"},
	{ID: "memnet", Title: "内存与网络", Question: "内存搬运与网络栈是不是瓶颈", Needs: "memnet/net 指标"},
	{ID: "views", Title: "十视图", Question: "关键路径、Roofline、A/B 与变化点", Needs: "spans + 可选 ops/events/metrics/sweep"},
	{ID: "runtime", Title: "进程与主机", Question: "host 资源紧不紧、推理端排队吗", Needs: "proc/system/prometheus"},
	{ID: "ops", Title: "算子级", Question: "哪个算子慢、搬了多少字节", Needs: "msprof（独立 `cann-ebpf ops`）"},
	{ID: "baseline", Title: "机器基线", Question: "这台机器是什么配置", Needs: "独立 `cann-ebpf baseline`"},
}

// groupSections maps a category to the report section ids it controls. A
// section can be owned by more than one category (blocking lives inside the
// host section), so visibility is the union of the selected groups.
var groupSections = map[string][]string{
	"verdicts": {"guide", "s-verdicts"},
	"host":     {"host"},
	"blocking": {"host"},
	"submit":   {"s-probestats", "s-memcpy", "s-doorbell"},
	"stacks":   {"flame"},
	"device":   {"device", "s-hccs"},
	"driver":   {"driver"},
	"memnet":   {"memnet"},
	"views":    {"s-views"},
	"runtime":  {"runtime"},
	"ops":      {"s-ops"},
}

// allSectionIDs is every section the template can render. Anything not selected
// is hidden, so an unknown future section stays hidden until it is mapped.
var allSectionIDs = []string{"guide", "s-verdicts", "host", "s-views", "s-probestats", "s-memcpy", "s-doorbell", "s-hccs", "device", "runtime", "driver", "memnet", "flame", "s-ops"}

// GroupIDs returns the ids in declaration order.
func GroupIDs() []string {
	out := make([]string, 0, len(AllGroups))
	for _, g := range AllGroups {
		out = append(out, g.ID)
	}
	return out
}

// ParseGroups validates a comma-separated category list. An empty string means
// "no filter" and returns nil.
func ParseGroups(csv string) ([]string, error) {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return nil, nil
	}
	valid := map[string]bool{}
	for _, id := range GroupIDs() {
		valid[id] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range strings.Split(csv, ",") {
		id := strings.ToLower(strings.TrimSpace(raw))
		if id == "" {
			continue
		}
		if !valid[id] {
			return nil, fmt.Errorf("unknown group %q (valid: %s)", id, strings.Join(GroupIDs(), ", "))
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// hiddenSections returns the section ids to hide for the selected groups.
func hiddenSections(groups []string) []string {
	if len(groups) == 0 {
		return nil
	}
	keep := map[string]bool{}
	for _, g := range groups {
		for _, sec := range groupSections[g] {
			keep[sec] = true
		}
	}
	var hidden []string
	for _, sec := range allSectionIDs {
		if !keep[sec] {
			hidden = append(hidden, sec)
		}
	}
	return hidden
}

// groupStyle hides the unselected sections and their navigation links. Hiding in
// CSS keeps the template and the embedded data untouched, so the same file still
// works if the reader wants to unhide a section in devtools.
func groupStyle(groups []string) string {
	hidden := hiddenSections(groups)
	if len(hidden) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<style id=\"group-filter\">\n")
	for _, sec := range hidden {
		fmt.Fprintf(&b, "section#%s, a[href=\"#%s\"]{display:none !important}\n", sec, sec)
	}
	b.WriteString("</style>\n")
	return b.String()
}

// FilterByGroups prunes payloads that the selected categories cannot render and
// records the selection on the document. Callers use it before Render.
func FilterByGroups(d *Data, groups []string) {
	filterDataByGroups(d, groups)
}

// filterDataByGroups drops payloads that no selected group can render. This is
// what keeps a per-group export small; the numbers that remain are untouched.
func filterDataByGroups(d *Data, groups []string) {
	if len(groups) == 0 {
		return
	}
	sel := map[string]bool{}
	for _, g := range groups {
		sel[g] = true
	}

	// The ten views are built from host spans plus optional metrics/ops/events.
	// Selecting views therefore keeps ViewsV2 even when host is not selected, but
	// the per-span payloads are only needed when a host-family category is also
	// selected. Keeping ViewsV2 alone makes `--groups views` a compact export.
	spanGroups := sel["host"] || sel["blocking"] || sel["verdicts"]
	if !spanGroups {
		d.Spans = nil
		d.Functions = nil
		d.Categories = nil
		d.CDF = nil
		d.Timeline = TimelineData{}
		d.Heatmap = HeatmapData{}
		d.Views = ReportViews{}
		if !sel["views"] {
			d.ViewsV2 = ReportViewsV2{}
		}
	}
	if !sel["stacks"] {
		d.Flamegraph = nil
	}
	if !sel["submit"] {
		d.ProbeStats = nil
		d.MemcpyDirections = nil
		d.DriverDoorbells = nil
		d.DriverDoorbellRatio = 0
	}
	if !sel["device"] {
		d.Device = nil
	}
	if !sel["ops"] {
		d.OpsTrace = nil
	}
	if d.Metrics != nil && d.Metrics.Available {
		keep := func(source string) bool {
			if sel["views"] {
				// Change-point and A/B views consume the metrics series directly.
				return true
			}
			s := strings.ToLower(source)
			switch {
			case strings.Contains(s, "dcmi"), strings.Contains(s, "npu-smi"):
				return sel["device"]
			case strings.Contains(s, "driver"):
				return sel["driver"]
			case strings.Contains(s, "memnet"), strings.HasPrefix(s, "net"), strings.Contains(s, "net-ebpf"):
				return sel["memnet"]
			default: // proc / system / prometheus and anything unknown
				return sel["runtime"]
			}
		}
		var series []MetricSeries
		for _, s := range d.Metrics.Series {
			if keep(s.Source) {
				series = append(series, s)
			}
		}
		var stats []MetricStat
		for _, s := range d.Metrics.Stats {
			if keep(s.Source) {
				stats = append(stats, s)
			}
		}
		d.Metrics.Series = series
		d.Metrics.Stats = stats
		if len(series) == 0 {
			d.Metrics.Available = false
			d.Metrics.Reason = "所选类别不包含指标来源：" + strings.Join(groups, ",")
		}
	}
	// A views-only export is self-contained: the change-point series and A/B
	// deltas are already embedded in ViewsV2, so the metric payload would only
	// bloat the file.
	if sel["views"] && len(sel) == 1 {
		d.Metrics = nil
	}
	d.Groups = append([]string(nil), groups...)
	sort.Strings(d.Groups)
}
