package probes

import (
	"fmt"
	"os"
	"strings"
)

// tracefsRoots is where a running kernel exposes tracepoint metadata. The
// debugfs path is the older location and still used on 5.10 openEuler.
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

// CheckKernelTracepointLayout verifies that the fields the compiled BPF reads are
// where it thinks they are. A mismatch means this kernel is not the layout the
// object was built for; running anyway would report wrong data with no error.
func CheckKernelTracepointLayout() error {
	var problems []string
	for _, expected := range expectedLayouts {
		text, path, err := tracepointFormat(expected.tracepoint)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		actual := parseTracepointFormat(text)
		for _, problem := range layoutMismatches(expected, actual) {
			problems = append(problems, fmt.Sprintf("%s (%s)", problem, path))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf(
		"kernel tracepoint layout does not match the compiled BPF object; refusing to collect "+
			"wrong data. Rebuild the BPF object for this kernel, or port it to CO-RE "+
			"(see docs/KNOWN-LIMITS.md). Details:\n  - %s",
		strings.Join(problems, "\n  - "))
}
