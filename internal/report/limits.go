package report

// Row caps shared by every renderer.
//
// HTML and Markdown used to pick their own numbers (HTML's --top default was 15,
// Markdown's function table capped at 20), so the same report showed different
// rows depending on the format. These constants are the only place a cap may be
// defined; both renderers and the CLI defaults read them.

const (
	// DefaultTopN is the number of functions/profiles in the TopN view. It is
	// also the default for the CLI's --top flag.
	DefaultTopN = 15
	// DefaultStackTopN caps stack-frame and op rows in the Markdown report.
	DefaultStackTopN = 15
	// DefaultOpsTopN caps operator rows in the Markdown report.
	DefaultOpsTopN = 15
	// DefaultOffCPUTopN caps off-CPU function rows.
	DefaultOffCPUTopN = 10
	// DefaultRuntimeMetricLimit caps the host/process metric table, which has
	// hundreds of rows.
	DefaultRuntimeMetricLimit = 40
)
