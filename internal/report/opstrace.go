package report

import (
	"cann-ebpf/internal/ops"
)

// OpsTrace is the op-level aggregate imported from an msprof trace. It is
// separate from ProbeStats on purpose: probe_stats counts host API calls inside
// the BPF probe, while this is what the device-side trace says per event,
// including the per-thread busy/gap split that shows where the idle time sits.
type OpsTrace struct {
	Source      string          `json:"source"`
	Tokens      int64           `json:"tokens,omitempty"`
	TotalEvents int64           `json:"total_events"`
	WindowS     float64         `json:"window_s"`
	ByName      []ops.NameRow   `json:"by_name"`
	ByThread    []ops.ThreadRow `json:"by_thread"`
}

// loadOpsTrace parses the trace given on the command line. A parse failure is a
// warning attached to the report, never a reason to lose the rest of the run.
func loadOpsTrace(path string, tokens int64, durUnit string) (*OpsTrace, []string, error) {
	if path == "" {
		return nil, nil, nil
	}
	if err := ops.SetDurUnit(durUnit); err != nil {
		return nil, []string{"ops trace: " + err.Error()}, nil
	}
	result, err := ops.ParsePathResult(path, tokens)
	if err != nil {
		return nil, []string{"ops trace: " + err.Error()}, nil
	}
	trace := &OpsTrace{
		Source:      path,
		Tokens:      result.Tokens,
		TotalEvents: result.TotalEvents,
		WindowS:     result.WindowS,
		ByName:      result.ByName,
		ByThread:    result.ByThread,
	}
	return trace, nil, nil
}
