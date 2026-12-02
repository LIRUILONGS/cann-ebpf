package report

import (
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"
)

func TestRenderGroupsListMarkdown(t *testing.T) {
	out, err := RenderGroupsList("")
	if err != nil {
		t.Fatalf("default format: %v", err)
	}
	md := string(out)
	if !strings.HasPrefix(md, "# 观测分类\n") {
		t.Fatalf("markdown must start with the heading, got %q", firstLine(md))
	}
	for _, g := range AllGroups {
		if !strings.Contains(md, g.ID) {
			t.Errorf("markdown is missing group id %q", g.ID)
		}
	}
	// The three 组合导出 examples, verbatim.
	for _, want := range []string{
		"cann-ebpf report --groups verdicts",
		"cann-ebpf report --groups host,blocking,stacks",
		"cann-ebpf report --split reports/",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown is missing example command %q", want)
		}
	}

	rows := 0
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "| ") {
			rows++
		}
	}
	if got, want := rows-2, len(AllGroups); got != want { // minus header and separator
		t.Errorf("table data rows = %d, want %d", got, want)
	}

	// Ops carries its msprof requirement into the 导出方式 cell.
	if !strings.Contains(md, "cann-ebpf report --msprof-trace <msprof.json> --groups ops") {
		t.Error("markdown should show the ops trace command")
	}
	if !strings.Contains(md, "`cann-ebpf baseline`") {
		t.Error("markdown should show the standalone baseline command")
	}
}

func TestRenderGroupsListJSON(t *testing.T) {
	out, err := RenderGroupsList("json")
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	// SetEscapeHTML(false) must leave the msprof placeholder readable.
	if !strings.Contains(string(out), "<msprof.json>") {
		t.Error("json must not HTML-escape the msprof placeholder")
	}

	var got GroupsJSON
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("json does not round-trip: %v", err)
	}
	if len(got.Groups) != len(AllGroups) {
		t.Fatalf("groups = %d, want %d", len(got.Groups), len(AllGroups))
	}
	if len(got.Export) != len(AllGroups) {
		t.Fatalf("export = %d, want %d", len(got.Export), len(AllGroups))
	}
	for i, g := range AllGroups {
		if got.Groups[i].ID != g.ID {
			t.Errorf("groups[%d] = %q, want %q (AllGroups order)", i, got.Groups[i].ID, g.ID)
		}
		if got.Export[i].ID != g.ID {
			t.Errorf("export[%d] = %q, want %q (AllGroups order)", i, got.Export[i].ID, g.ID)
		}
	}

	byID := map[string]GroupExport{}
	for _, e := range got.Export {
		byID[e.ID] = e
	}
	if e := byID["baseline"]; e.InReport {
		t.Errorf("baseline must not be in_report: %+v", e)
	} else if e.Command == "" {
		t.Error("baseline must name its own command")
	}
	if !strings.HasPrefix(byID["baseline"].Command, "cann-ebpf baseline") {
		t.Errorf("baseline command = %q", byID["baseline"].Command)
	}
	if e := byID["host"]; !e.InReport {
		t.Errorf("host must be in_report: %+v", e)
	}
	if e := byID["ops"]; !e.InReport || !strings.Contains(e.Command, "--msprof-trace") {
		t.Errorf("ops must be in_report and mention the trace: %+v", e)
	}
	if !strings.Contains(byID["verdicts"].Command, "--groups verdicts") {
		t.Errorf("verdicts command = %q", byID["verdicts"].Command)
	}
}

func TestRenderGroupsListCSV(t *testing.T) {
	out, err := RenderGroupsList("csv")
	if err != nil {
		t.Fatalf("csv: %v", err)
	}
	records, err := csv.NewReader(strings.NewReader(string(out))).ReadAll()
	if err != nil {
		t.Fatalf("csv does not parse: %v", err)
	}
	if len(records) != len(AllGroups)+1 {
		t.Fatalf("records = %d, want %d (header + groups)", len(records), len(AllGroups)+1)
	}
	wantHeader := []string{"id", "title", "question", "needs", "in_report", "command"}
	for i, h := range wantHeader {
		if records[0][i] != h {
			t.Errorf("header[%d] = %q, want %q", i, records[0][i], h)
		}
	}
	for i, g := range AllGroups {
		row := records[i+1]
		if len(row) != len(wantHeader) {
			t.Fatalf("row %d has %d columns, want %d", i+1, len(row), len(wantHeader))
		}
		if row[0] != g.ID || row[1] != g.Title || row[2] != g.Question || row[3] != g.Needs {
			t.Errorf("row %d = %v, want %+v", i+1, row, g)
		}
		wantIn := "true"
		if g.ID == "baseline" {
			wantIn = "false"
		}
		if row[4] != wantIn {
			t.Errorf("%s in_report = %q, want %q", g.ID, row[4], wantIn)
		}
		if row[5] == "" {
			t.Errorf("%s has an empty command", g.ID)
		}
	}
}

func TestRenderGroupsListCSVQuoting(t *testing.T) {
	// Synthetic taxonomy: never mutate the global AllGroups.
	groups := []Group{{
		ID:       "synthetic",
		Title:    "标题,带逗号",
		Question: `问题含"引号"`,
		Needs:    "第一行\n第二行",
	}}
	out, err := renderGroupsListCSV(groups)
	if err != nil {
		t.Fatalf("csv: %v", err)
	}
	records, err := csv.NewReader(strings.NewReader(string(out))).ReadAll()
	if err != nil {
		t.Fatalf("quoted csv does not parse: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	if got := records[1][1]; got != groups[0].Title {
		t.Errorf("comma title = %q, want %q", got, groups[0].Title)
	}
	if got := records[1][2]; got != groups[0].Question {
		t.Errorf("quoted question = %q, want %q", got, groups[0].Question)
	}
	if got := records[1][3]; got != groups[0].Needs {
		t.Errorf("multiline needs = %q, want %q", got, groups[0].Needs)
	}
	if !strings.Contains(string(out), `"标题,带逗号"`) {
		t.Error("comma-containing title must be quoted in the raw CSV")
	}
}

func TestRenderGroupsListUnknownFormat(t *testing.T) {
	if _, err := RenderGroupsList("yaml"); err == nil {
		t.Fatal("unknown format must return an error")
	} else {
		if !strings.Contains(err.Error(), "md") || !strings.Contains(err.Error(), "json") || !strings.Contains(err.Error(), "csv") {
			t.Errorf("error must name the accepted formats, got %q", err)
		}
		if !strings.Contains(err.Error(), "yaml") {
			t.Errorf("error must name the rejected format, got %q", err)
		}
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
