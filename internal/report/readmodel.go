package report

import (
	"cann-ebpf/internal/profile"
	"cann-ebpf/internal/runlog"
)

// reportOp is the report layer's view of one span, projected through the shared
// profile read model.
//
// The report keeps per-span detail (percentiles, heatmap cells, scatter points,
// TID lanes) and therefore cannot fold evidence away. What it must not do is
// re-implement the duration/attribution semantics: those live in
// profile.OpFromSpan. This adapter adds only the report's historical display
// fallbacks ("(unknown)" / "other"), which are part of the rendered JSON
// contract.
type reportOp struct {
	op       profile.Op
	function string
	category string // raw category; empty stays empty
}

// reportOps projects every span once. Callers must not re-derive duration or
// labels from the raw span afterwards.
func reportOps(spans []runlog.Span) []reportOp {
	ops := make([]reportOp, len(spans))
	for i, span := range spans {
		op := profile.OpFromSpan(span)
		function := op.Name
		if function == "" {
			function = "(unknown)"
		}
		ops[i] = reportOp{op: op, function: function, category: op.Category}
	}
	return ops
}

// wallNS is the span's host wall duration as measured by the profile model. It
// never invents time: a span without usable timing contributes 0.
func (r reportOp) wallNS() int64 {
	return r.op.WallNS
}

// displayCategory is the label used in rendered rows. The report has always
// shown an empty category as "other"; that fallback stays here so grouping can
// still prefer the first non-empty category of a function.
func (r reportOp) displayCategory() string {
	if r.category == "" {
		return "other"
	}
	return r.category
}
