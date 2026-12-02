package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The op-level section is driven entirely by the optional trace flag, so the
// loader has to fail soft: a bad trace must not cost the whole report.
func TestLoadOpsTraceRejectsNonTrace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "msprof_1.json")
	if err := os.WriteFile(path, []byte(`{"name":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	trace, warnings, err := loadOpsTrace(path, 0, "us")
	if err != nil {
		t.Fatalf("loadOpsTrace returned err = %v, want soft warning", err)
	}
	if trace != nil {
		t.Fatalf("trace = %+v, want nil for a non-trace file", trace)
	}
	if len(warnings) == 0 {
		t.Fatal("want a warning explaining why the trace was skipped")
	}
}

func TestLoadOpsTraceAggregates(t *testing.T) {
	dir := t.TempDir()
	type ev struct {
		Name string  `json:"name"`
		PID  int     `json:"pid"`
		TID  int     `json:"tid"`
		TS   string  `json:"ts"`
		PH   string  `json:"ph"`
		Dur  float64 `json:"dur"`
	}
	events := []ev{
		{"aclrtMemcpyAsync", 1, 7, "1000.000", "X", 20},
		{"Runtime@EventSynchronize", 1, 8, "1000.000", "X", 300},
		{"aclrtMemcpyAsync", 1, 7, "2000.000", "X", 20},
		{"Runtime@EventSynchronize", 1, 8, "2000.000", "X", 300},
	}
	raw, _ := json.Marshal(events)
	path := filepath.Join(dir, "trace.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	trace, warnings, err := loadOpsTrace(path, 100, "us")
	if err != nil {
		t.Fatalf("loadOpsTrace: %v", err)
	}
	if trace == nil {
		t.Fatalf("trace = nil, warnings = %v", warnings)
	}
	if trace.Tokens != 100 {
		t.Fatalf("tokens = %d, want 100", trace.Tokens)
	}
	if len(trace.ByName) != 2 {
		t.Fatalf("by_name rows = %d, want 2", len(trace.ByName))
	}
	var memcpyRowFound bool
	for _, row := range trace.ByName {
		if row.Name != "aclrtMemcpyAsync" {
			continue
		}
		memcpyRowFound = true
		if row.Count != 2 {
			t.Errorf("count = %d, want 2", row.Count)
		}
		// 2 x 20 us at --dur-unit us => 40000 ns => 0.04 ms
		if got := row.SumDurMS; got < 0.039 || got > 0.041 {
			t.Errorf("sum_dur_ms = %v, want 0.04", got)
		}
		if got := row.PerToken; got != 0.02 {
			t.Errorf("per_token = %v, want 0.02", got)
		}
	}
	if !memcpyRowFound {
		t.Fatal("aclrtMemcpyAsync missing from by_name")
	}
	if len(trace.ByThread) != 2 {
		t.Fatalf("by_thread rows = %d, want 2", len(trace.ByThread))
	}
}
