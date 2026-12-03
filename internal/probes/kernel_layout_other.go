//go:build !linux

package probes

// CheckKernelTracepointLayout is a no-op off Linux: tracefs does not exist, and
// the probes themselves cannot load there either.
func CheckKernelTracepointLayout() error { return nil }
