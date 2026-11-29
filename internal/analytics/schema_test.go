package analytics

import (
	"encoding/json"
	"testing"
	"time"
)

func TestNewDocumentFillsDerivedFields(t *testing.T) {
	rows := []Row{{Metric: "npu_hbm_used_ratio", Kind: "gauge", Count: 3}}
	doc := NewDocument(time.Minute, map[string]string{"driver_version": "25.2.1"}, rows, nil)
	if doc.Schema != SchemaV1 {
		t.Fatalf("schema = %q", doc.Schema)
	}
	if doc.RowCount != 1 || len(doc.Rows) != 1 {
		t.Fatalf("rows = %d/%d", doc.RowCount, len(doc.Rows))
	}
	if doc.Verdicts == nil {
		t.Fatal("verdicts must be an empty slice, not nil (nil marshals to null)")
	}
	if doc.WindowSec != 60 {
		t.Fatalf("window_seconds = %v", doc.WindowSec)
	}
	if err := doc.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestDocumentValidateRejectsBadInput(t *testing.T) {
	cases := []Document{
		{Schema: "wrong", WindowSec: 60},
		{Schema: SchemaV1, WindowSec: 0},
		{Schema: SchemaV1, WindowSec: 60, Rows: []Row{{Metric: "", Kind: "gauge"}}},
		{Schema: SchemaV1, WindowSec: 60, Rows: []Row{{Metric: "m", Kind: "weird"}}},
	}
	for i, doc := range cases {
		if err := doc.Validate(); err == nil {
			t.Errorf("case %d should fail validation", i)
		}
	}
}

func TestDocumentMarshalsWithSchemaAndPlatform(t *testing.T) {
	doc := NewDocument(time.Minute, map[string]string{"kernel_release": "5.10"}, nil, nil)
	payload, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	text := string(payload)
	for _, want := range []string{`"schema":"cann.observation.v1"`, `"kernel_release":"5.10"`, `"rows":[]`} {
		if !contains(text, want) {
			t.Errorf("missing %s in %s", want, text)
		}
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
