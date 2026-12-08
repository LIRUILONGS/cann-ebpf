package device

import (
	"strings"
	"testing"
)

func TestScanSpansPreservesFileOrder(t *testing.T) {
	input := strings.Join([]string{
		`{"schema":"cann.device.v1","kind":"KERNEL","name":"later","start_ns":200,"end_ns":300,"duration_ns":100}`,
		"",
		`{"schema":"cann.device.v1","kind":"API","name":"earlier","start_ns":100,"end_ns":150,"duration_ns":50}`,
	}, "\n")

	var got []Span
	if err := ScanSpans(strings.NewReader(input), func(span Span) error {
		got = append(got, span)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("records = %d, want 2", len(got))
	}
	if got[0].Name != "later" || got[1].Name != "earlier" {
		t.Fatalf("file order was not preserved: %+v", got)
	}
}

func TestReadSpansSortsByStart(t *testing.T) {
	input := strings.Join([]string{
		`{"schema":"cann.device.v1","kind":"KERNEL","name":"later","start_ns":200,"end_ns":300,"duration_ns":100}`,
		`{"schema":"cann.device.v1","kind":"API","name":"earlier","start_ns":100,"end_ns":150,"duration_ns":50}`,
	}, "\n")

	spans, err := ReadSpans(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 2 || spans[0].Name != "earlier" || spans[1].Name != "later" {
		t.Fatalf("sort order = %+v", spans)
	}
}

func TestScanSpansReportsMalformedLine(t *testing.T) {
	input := "{\"schema\":\"cann.device.v1\",\"kind\":\"API\",\"start_ns\":1,\"end_ns\":2}\nnot-json\n"
	err := ScanSpans(strings.NewReader(input), func(span Span) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("error = %v", err)
	}
}
