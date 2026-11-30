package report

import (
	"cann-ebpf/internal/diagnose"
)

// buildReportVerdicts reuses the diagnose rules so the HTML shows exactly the
// conclusions `cann-ebpf diagnose` prints.
//
// Without this the report could render charts whose shape contradicts the text
// diagnosis: the rules (launch_storm, handle_churn, device_pipes_underutilized,
// engine_stalled, memcpy_dominated) were computed but never reached the page.
//
// diagnose.Build runs again here rather than threading a Report through every
// signature; report generation is offline and already O(spans), so the extra
// pass is acceptable and keeps the two entry points independent.
func buildReportVerdicts(in *diagnose.Input, opts Options) []diagnose.Verdict {
	if in == nil {
		return nil
	}
	doc, err := diagnose.Build(in, diagnose.Options{TopN: opts.TopN})
	if err != nil {
		return nil
	}
	return doc.Verdicts
}
