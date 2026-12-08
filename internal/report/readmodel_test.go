package report

import (
	"testing"

	"cann-ebpf/internal/runlog"
)

// oldSpanDurationNS pins the behaviour the report had before it delegated to the
// profile read model. Equivalence is asserted over the interesting shapes:
// explicit duration, duration+end/start, end-start fallback, no timing at all,
// and inconsistent (negative) timing.
func oldSpanDurationNS(span runlog.Span) int64 {
	if span.DurationNS > 0 {
		return span.DurationNS
	}
	start := span.StartNS
	if start <= 0 {
		start = span.TsNS
	}
	end := span.EndNS
	duration := end - start
	if duration < 0 {
		return 0
	}
	return duration
}

func TestSpanDurationDelegationMatchesLegacyBehaviour(t *testing.T) {
	cases := []runlog.Span{
		{DurationNS: 100, StartNS: 1, EndNS: 2},
		{DurationNS: 0, StartNS: 10, EndNS: 60},
		{DurationNS: 0, TsNS: 10, EndNS: 60},
		{DurationNS: 0, TsNS: 10},
		{DurationNS: -5, StartNS: 10, EndNS: 20},
		{DurationNS: 0, StartNS: 20, EndNS: 10},
	}
	for i, span := range cases {
		if got, want := spanDurationNS(span), oldSpanDurationNS(span); got != want {
			t.Fatalf("case %d: spanDurationNS = %d, legacy = %d (%+v)", i, got, want, span)
		}
	}
}

func TestReportOpsPreserveDisplayFallbacks(t *testing.T) {
	spans := []runlog.Span{
		{Function: "", Category: "", DurationNS: 5},
		{Function: "fn", Category: "", DurationNS: 7},
		{Function: "fn", Category: "sync", DurationNS: 9},
	}
	ops := reportOps(spans)
	if len(ops) != 3 {
		t.Fatalf("ops = %d", len(ops))
	}
	if ops[0].function != "(unknown)" || ops[0].displayCategory() != "other" {
		t.Fatalf("empty span labels = %q/%q", ops[0].function, ops[0].displayCategory())
	}
	if ops[1].category != "" || ops[1].displayCategory() != "other" {
		t.Fatalf("raw category must stay empty for first-non-empty grouping: %+v", ops[1])
	}
	if ops[2].displayCategory() != "sync" {
		t.Fatalf("category = %q", ops[2].displayCategory())
	}
}

func TestBuildCategoriesAndFunctionsMatchLegacyAggregation(t *testing.T) {
	spans := []runlog.Span{
		{Function: "a", Category: "sync", DurationNS: 10},
		{Function: "a", Category: "sync", DurationNS: 20},
		{Function: "b", Category: "", DurationNS: 5},
		{Function: "", Category: "memory", DurationNS: 0, StartNS: 1, EndNS: 4},
	}
	categories := buildCategories(spans)
	gotCategories := map[string]CategoryRow{}
	for _, row := range categories {
		gotCategories[row.Category] = row
	}
	// The span with no usable timing still counts, with 0 ns; the empty-category
	// span with 5 ns is displayed as "other".
	if row := gotCategories["other"]; row.Count != 1 || row.TotalMS != 0.000005 {
		t.Fatalf("other category = %+v", row)
	}
	if row := gotCategories["sync"]; row.Count != 2 || row.TotalMS != 0.00003 {
		t.Fatalf("sync category = %+v", row)
	}
	if row := gotCategories["memory"]; row.Count != 1 || row.TotalMS != 0.000003 {
		t.Fatalf("memory category = %+v", row)
	}

	_, aggs := buildFunctions(spans, Options{SlowThresholdNS: 1000, TopN: 100})
	if aggs["a"] == nil || aggs["a"].totalNS != 30 || len(aggs["a"].durations) != 2 {
		t.Fatalf("function a = %+v", aggs["a"])
	}
	if aggs["b"] == nil || aggs["b"].totalNS != 5 || aggs["b"].category != "" {
		t.Fatalf("function b = %+v", aggs["b"])
	}
	if aggs["(unknown)"] == nil || aggs["(unknown)"].totalNS != 3 {
		t.Fatalf("unknown function = %+v", aggs["(unknown)"])
	}
}
