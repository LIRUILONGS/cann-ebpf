package probes

import (
	"fmt"
	"os"
	"strings"

	"github.com/cilium/ebpf"
)

// tracefsRoots is where a running kernel exposes tracepoint metadata. The
// debugfs path is the older location and is still what 5.10 openEuler mounts.
var tracefsRoots = []string{
	"/sys/kernel/tracing",
	"/sys/kernel/debug/tracing",
}

// tracepointFormat reads one tracepoint's format file from the first tracefs
// root that has it.
func tracepointFormat(tracepoint string) (string, string, error) {
	for _, root := range tracefsRoots {
		path := root + "/events/" + tracepoint + "/format"
		data, err := os.ReadFile(path)
		if err == nil {
			return string(data), path, nil
		}
	}
	return "", "", fmt.Errorf("tracepoint %s not found under %s", tracepoint, strings.Join(tracefsRoots, " or "))
}

// loadTracepointOffsets reads the tracefs format files and resolves every field
// the BPF object needs. A missing tracepoint or field is an error: collecting
// with a guessed offset would report wrong data.
func loadTracepointOffsets() (tracepointOffsets, error) {
	formats := map[string]map[string]int{}
	var missing []string
	for _, req := range offsetRequirements {
		if _, done := formats[req.tracepoint]; done {
			continue
		}
		text, _, err := tracepointFormat(req.tracepoint)
		if err != nil {
			missing = append(missing, err.Error())
			continue
		}
		formats[req.tracepoint] = parseTracepointFormat(text)
	}
	offsets, problems := resolveOffsets(formats)
	problems = append(missing, problems...)
	if len(problems) > 0 {
		return offsets, fmt.Errorf("cannot determine tracepoint offsets for this kernel: %s",
			strings.Join(problems, "; "))
	}
	return offsets, nil
}

// configureTracepointOffsets writes the offsets into the BPF map before the
// tracepoint programs run.
func configureTracepointOffsets(coll *ebpf.Collection) error {
	offsets, err := loadTracepointOffsets()
	if err != nil {
		return err
	}
	m, ok := coll.Maps["tp_offsets_map"]
	if !ok {
		return fmt.Errorf("BPF object has no tp_offsets_map; rebuild internal/probes/bpf/cann.bpf.c")
	}
	var key uint32
	if err := m.Put(&key, &offsets); err != nil {
		return fmt.Errorf("write tp_offsets_map: %w", err)
	}
	return nil
}

// CheckKernelTracepointLayout reports whether this kernel exposes every field the
// BPF object reads. preflight calls it so an unsupported kernel is rejected before
// any probe is attached.
func CheckKernelTracepointLayout() error {
	_, err := loadTracepointOffsets()
	return err
}
