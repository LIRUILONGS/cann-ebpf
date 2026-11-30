package diagnose

import (
	"testing"

	"cann-ebpf/internal/runlog"
)

func span(fn, category string, durNS int64) runlog.Span {
	return runlog.Span{Function: fn, Category: category, DurationNS: durNS}
}

func memcpySpan(fn string, durNS, size int64, kind int32) runlog.Span {
	s := span(fn, "submit", durNS)
	s.SizeBytes = &size
	s.MemcpyKind = &kind
	return s
}

func verdictByCode(verdicts []Verdict, code string) *Verdict {
	for i := range verdicts {
		if verdicts[i].Verdict == code {
			return &verdicts[i]
		}
	}
	return nil
}

// The production symptom: memcpy at 2458/s while the compute pipes idled.
func TestWorkloadVerdictsFlagsMemcpyDominance(t *testing.T) {
	var spans []runlog.Span
	for i := 0; i < 100; i++ {
		spans = append(spans, memcpySpan("aclrtMemcpyAsync", 900_000, 1<<20, 2))
	}
	for i := 0; i < 10; i++ {
		spans = append(spans, span("aclrtCreateStream", "handle", 1_000))
	}
	verdicts := buildWorkloadVerdicts(spans, int64(1e9))
	found := verdictByCode(verdicts, "memcpy_dominated")
	if found == nil {
		t.Fatalf("expected memcpy_dominated, got %+v", verdicts)
	}
	if found.Confidence <= 0 {
		t.Fatal("verdict must carry confidence")
	}
	if len(found.Evidence) == 0 {
		t.Fatal("verdict must carry evidence")
	}
}

func TestWorkloadVerdictsFlagsHandleChurn(t *testing.T) {
	var spans []runlog.Span
	// 200 create/destroy calls in one second is far above the observed baseline.
	for i := 0; i < 200; i++ {
		spans = append(spans, span("aclrtDestroyEvent", "handle", 9_000))
	}
	verdicts := buildWorkloadVerdicts(spans, int64(1e9))
	if verdictByCode(verdicts, "handle_churn") == nil {
		t.Fatalf("expected handle_churn, got %+v", verdicts)
	}
}

// "No submit observed" must be reported as an observation gap, not as proof the
// device did nothing.
func TestWorkloadVerdictsReportsMissingSubmit(t *testing.T) {
	var spans []runlog.Span
	for i := 0; i < 60; i++ {
		spans = append(spans, span("aclrtCreateStream", "handle", 1_000))
	}
	found := verdictByCode(buildWorkloadVerdicts(spans, int64(1e9)), "no_submit_observed")
	if found == nil {
		t.Fatal("expected no_submit_observed")
	}
	if found.Confidence >= 0.7 {
		t.Fatalf("absence of evidence must stay low confidence, got %v", found.Confidence)
	}
}

func TestWorkloadVerdictsQuietOnHealthyMix(t *testing.T) {
	var spans []runlog.Span
	for i := 0; i < 100; i++ {
		spans = append(spans, span("aclrtLaunchKernel", "submit", 5_000))
	}
	for i := 0; i < 100; i++ {
		spans = append(spans, memcpySpan("aclrtMemcpyAsync", 1_000, 4096, 1))
	}
	if verdicts := buildWorkloadVerdicts(spans, int64(1e9)); len(verdicts) != 0 {
		t.Fatalf("healthy mix produced %+v", verdicts)
	}
}

func TestWorkloadVerdictsSkipTinySamples(t *testing.T) {
	if verdicts := buildWorkloadVerdicts([]runlog.Span{span("aclrtMemcpyAsync", "submit", 1000)}, int64(1e9)); len(verdicts) != 0 {
		t.Fatalf("small sample must not produce verdicts: %+v", verdicts)
	}
}

func TestMemcpyDirection(t *testing.T) {
	cases := map[int32]string{0: "h2h", 1: "h2d", 2: "d2h", 3: "d2d", 9: "kind_9"}
	for kind, want := range cases {
		if got := memcpyDirection(kind); got != want {
			t.Errorf("kind %d = %q, want %q", kind, got, want)
		}
	}
}
