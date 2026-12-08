package runlog

import (
	"errors"
	"strings"
	"testing"
)

func TestScanSpansStreamsAndSkipsBlankLines(t *testing.T) {
	input := strings.Join([]string{
		`{"schema":"cann.span.v1","run_id":"r","profile":"p","ts_ns":10,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":5,"span_id":"s1"}`,
		"",
		`{"schema":"cann.span.v1","run_id":"r","profile":"p","ts_ns":20,"pid":1,"tid":3,"tgid":1,"function":"B","category":"event","duration_ns":7,"span_id":"s2","future":true}`,
	}, "\n")

	var got []Span
	if err := ScanSpans(strings.NewReader(input), func(span Span) error {
		got = append(got, span)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("spans = %d, want 2", len(got))
	}
	if got[0].Function != "A" || got[1].Function != "B" {
		t.Fatalf("functions = %q, %q", got[0].Function, got[1].Function)
	}
	if len(got[1].UnknownFields) != 1 || got[1].UnknownFields[0].Name != "future" {
		t.Fatalf("unknown fields were not preserved in streaming mode: %+v", got[1].UnknownFields)
	}
}

func TestScanSpansStopsAtYieldError(t *testing.T) {
	input := strings.Join([]string{
		`{"schema":"cann.span.v1","run_id":"r","profile":"p","ts_ns":10,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":5,"span_id":"s1"}`,
		`{"schema":"cann.span.v1","run_id":"r","profile":"p","ts_ns":20,"pid":1,"tid":3,"tgid":1,"function":"B","category":"event","duration_ns":7,"span_id":"s2"}`,
	}, "\n")

	seen := 0
	err := ScanSpans(strings.NewReader(input), func(span Span) error {
		seen++
		return errors.New("stop scan")
	})
	if err == nil || !strings.Contains(err.Error(), "line 1") || !strings.Contains(err.Error(), "stop") {
		t.Fatalf("error = %v", err)
	}
	if seen != 1 {
		t.Fatalf("yield called %d times, want 1", seen)
	}
}

func TestReadSpansReturnsPartialEvidenceOnMalformedLine(t *testing.T) {
	input := strings.Join([]string{
		`{"schema":"cann.span.v1","run_id":"r","profile":"p","ts_ns":10,"pid":1,"tid":2,"tgid":1,"function":"A","category":"sync","duration_ns":5,"span_id":"s1"}`,
		`not-json`,
	}, "\n")

	spans, err := ReadSpans(strings.NewReader(input))
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("error = %v", err)
	}
	if len(spans) != 1 || spans[0].Function != "A" {
		t.Fatalf("partial spans = %+v", spans)
	}
}
