package baseline

import (
	"context"
	"os/exec"
)

// ExecRunner is the production CommandRunner: it executes a read-only tool and
// returns its stdout. Only stdout is captured because every tool this package
// calls prints its payload there and writes warnings to stderr.
type ExecRunner struct{}

// Run implements CommandRunner.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

// NewExecRunner returns the production runner. Callers that build Options
// themselves (the CLI, for example) should set Run to this so that dmidecode
// and npu-smi are actually executed; leaving Run nil deliberately disables
// every external tool and makes the collectors record why they are unavailable.
func NewExecRunner() CommandRunner { return ExecRunner{} }
