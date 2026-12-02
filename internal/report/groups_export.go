package report

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"strings"
)

// GroupsJSON is the machine-readable form of the category list, so tooling can
// enumerate what a report can export without scraping the CLI help.
type GroupsJSON struct {
	Groups []Group       `json:"groups"`
	Export []GroupExport `json:"export"`
}

// GroupExport describes how one category is produced.
type GroupExport struct {
	ID       string `json:"id"`
	InReport bool   `json:"in_report"` // false for baseline, which has its own command
	Command  string `json:"command,omitempty"`
}

// groupProducers is the escape hatch for categories that are not produced by the
// plain `report --groups <id>` path. Everything not listed here is an in-report
// category whose payload is embedded under that id.
//
//   - ops is rendered by report, but only when an msprof trace is supplied, so the
//     command has to mention --msprof-trace; without it the category is empty.
//   - baseline is a separate command with its own HTML/JSON/MD output.
var groupProducers = map[string]GroupExport{
	"ops":      {ID: "ops", InReport: true, Command: "cann-ebpf report --msprof-trace <msprof.json> --groups ops"},
	"baseline": {ID: "baseline", InReport: false, Command: "cann-ebpf baseline"},
}

// RenderGroupsList renders the category list in the requested format.
// Supported: "md" (default), "json", "csv". The order is always AllGroups order,
// so the three formats and the terminal table (printReportGroups) agree.
func RenderGroupsList(format string) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "md":
		return renderGroupsListMD(AllGroups), nil
	case "json":
		return renderGroupsListJSON(AllGroups)
	case "csv":
		return renderGroupsListCSV(AllGroups)
	default:
		return nil, fmt.Errorf("groups: unsupported format %q (want md, json or csv)", format)
	}
}

// renderGroupsListJSON serialises the taxonomy plus the export map. The encoder is
// used instead of json.MarshalIndent so that SetEscapeHTML(false) keeps the
// commands readable: without it `<msprof.json>` would become \u003cmsprof.json\u003e.
func renderGroupsListJSON(groups []Group) ([]byte, error) {
	payload := GroupsJSON{
		Groups: append([]Group(nil), groups...),
		Export: groupsExportRows(groups),
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		return nil, fmt.Errorf("groups: marshal json: %w", err)
	}
	return buf.Bytes(), nil
}

// groupsExportRows builds one export entry per group, preserving the input order.
// It does not touch AllGroups, so tests can pass a synthetic taxonomy.
func groupsExportRows(groups []Group) []GroupExport {
	out := make([]GroupExport, 0, len(groups))
	for _, g := range groups {
		out = append(out, groupExportFor(g))
	}
	return out
}

// groupExportFor resolves how a single category is produced.
func groupExportFor(g Group) GroupExport {
	if e, ok := groupProducers[g.ID]; ok {
		return e
	}
	return GroupExport{
		ID:       g.ID,
		InReport: true,
		Command:  "cann-ebpf report --groups " + g.ID,
	}
}

// renderGroupsListMD renders the human-readable taxonomy. It is the exportable
// counterpart of docs/OBSERVATION-CATEGORIES.md and the terminal table.
func renderGroupsListMD(groups []Group) []byte {
	var b strings.Builder
	b.WriteString("# 观测分类\n\n")
	b.WriteString("观测分类是按「回答什么问题」切分的视图，而不是按数据源切分：同一个数据源可以同时服务多个类别。\n\n")
	b.WriteString("| ID | 名称 | 回答什么问题 | 需要的数据 | 导出方式 |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	for _, g := range groups {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n",
			mdCell(g.ID), mdCell(g.Title), mdCell(g.Question), mdCell(g.Needs), groupExportLabel(g))
	}
	b.WriteString("\n## 组合导出\n\n")
	b.WriteString("单个类别（只导判定结论）：\n\n```bash\ncann-ebpf report --groups verdicts\n```\n\n")
	b.WriteString("多个类别合并到同一个文件：\n\n```bash\ncann-ebpf report --groups host,blocking,stacks\n```\n\n")
	b.WriteString("每个类别拆成一个文件：\n\n```bash\ncann-ebpf report --split reports/\n```\n")
	return []byte(b.String())
}

// groupExportLabel is the 导出方式 cell: in-report categories get the short
// `report --groups <id>` form, while separate commands (baseline) and ones that
// need extra input (ops) show their exact command.
func groupExportLabel(g Group) string {
	e := groupExportFor(g)
	if _, special := groupProducers[g.ID]; special {
		return "`" + mdCell(e.Command) + "`"
	}
	return "`report --groups " + mdCell(g.ID) + "`"
}

// mdCell keeps a value inside one Markdown table cell.
func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.ReplaceAll(s, "\r", " ")
}

// renderGroupsListCSV renders machine columns (English headers). encoding/csv
// applies RFC 4180 quoting, so commas, quotes and newlines in titles survive.
func renderGroupsListCSV(groups []Group) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.Write([]string{"id", "title", "question", "needs", "in_report", "command"}); err != nil {
		return nil, fmt.Errorf("groups: write csv header: %w", err)
	}
	for _, g := range groups {
		e := groupExportFor(g)
		row := []string{
			g.ID,
			g.Title,
			g.Question,
			g.Needs,
			fmt.Sprintf("%t", e.InReport),
			e.Command,
		}
		if err := w.Write(row); err != nil {
			return nil, fmt.Errorf("groups: write csv row %q: %w", g.ID, err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, fmt.Errorf("groups: flush csv: %w", err)
	}
	return buf.Bytes(), nil
}
