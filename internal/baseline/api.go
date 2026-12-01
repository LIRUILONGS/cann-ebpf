package baseline

import (
	"context"
	"time"
)

// CommandRunner runs a read-only external tool. It is injectable so tests never
// depend on the host having npu-smi, lspci or ethtool installed.
type CommandRunner interface {
	// Run executes name with args and returns stdout. A non-zero exit or a
	// missing binary must be returned as an error; callers degrade gracefully.
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Options controls one collection pass. All roots are overridable so tests can
// point at a fixture tree instead of the live system.
type Options struct {
	// ProcRoot defaults to /proc.
	ProcRoot string
	// SysRoot defaults to /sys.
	SysRoot string
	// RootPrefix is prepended to absolute paths read from config files such as
	// /etc/os-release; empty means the live filesystem.
	RootPrefix string

	// Run executes external tools; nil uses the real executor.
	Run CommandRunner

	// NoRedact disables identifier masking. Redaction is on by default, so a
	// caller who needs raw serial numbers or MACs must opt out explicitly.
	NoRedact bool

	// Redact is derived in normalize from NoRedact; do not set it directly.
	Redact bool

	// IncludeDMI enables dmidecode-backed DIMM details. It needs root, so a
	// failure only adds an Unavailable entry.
	IncludeDMI bool

	// Timeout bounds each external command. Defaults to 5s.
	Timeout time.Duration

	// ToolVersion is copied into the document.
	ToolVersion string

	// Now is injectable for deterministic tests; nil uses time.Now.
	Now func() time.Time
}

func (o *Options) normalize() {
	if o.ProcRoot == "" {
		o.ProcRoot = "/proc"
	}
	if o.SysRoot == "" {
		o.SysRoot = "/sys"
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	// Redaction is the safe default: the caller must explicitly disable it.
	o.Redact = !o.NoRedact
}

// Collect gathers the inventory. System sections are best-effort: a failure in
// one section is recorded in Unavailable and does not abort the rest. Only a
// total inability to start (for example an unusable proc root) returns an error.
func Collect(ctx context.Context, opts Options) (*Baseline, error) {
	opts.normalize()

	b := &Baseline{
		Schema:      SchemaV1,
		GeneratedAt: opts.Now().UTC().Format(time.RFC3339),
		ToolVersion: opts.ToolVersion,
	}

	if err := collectSystem(ctx, &opts, b); err != nil {
		return nil, err
	}
	// NPU inventory is optional: a machine without Ascend hardware still gets a
	// useful baseline, so a failure here is recorded, not fatal.
	collectNPU(ctx, &opts, b)
	collectCANN(ctx, &opts, b)

	if opts.Redact {
		redactBaseline(b)
	}
	return b, nil
}

// unavailable records one missing field. It keeps the reason wording consistent.
func (b *Baseline) unavailable(section, field, reason string) {
	b.Unavailable = append(b.Unavailable, Unavailable{Section: section, Field: field, Reason: reason})
}
