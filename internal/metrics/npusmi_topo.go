package metrics

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// npuTopoRow matches one matrix row: the device label followed by N link cells
// and the trailing CPU affinity column.
var npuTopoRow = regexp.MustCompile(`^NPU(\d+)\s+(.+?)\s{2,}(\S+)\s*$`)

// collectTopo parses `npu-smi info -t topo` into two static info metrics.
//
// The topology is fixed for the lifetime of the host, so it is collected once
// and cached by the caller. It is worth recording for two reasons:
//   - an HCCS link that is shown here but carries no traffic (or vice versa)
//     is a real discrepancy, not a chart artefact;
//   - the CPU affinity column explains scheduling jitter: a worker pinned to
//     CPUs that share an NUMA node with a different card shows up as cross-socket
//     traffic that no NPU metric reveals.
func collectTopo(ctx context.Context, runner CommandRunner, command string, wanted map[int]bool) ([]Point, []string) {
	raw, err := runner(ctx, command, "info", "-t", "topo")
	if err != nil {
		return nil, []string{"npu-smi -t topo: " + err.Error()}
	}
	var points []Point
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, " \t")
		match := npuTopoRow.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		source, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		// Topology is host-wide, but a source instance is scoped to the devices
		// it was asked for; emitting peers' rows here would break that contract.
		if len(wanted) > 0 && !wanted[source] {
			continue
		}
		cells := strings.Fields(match[2])
		affinity := match[3]
		device := fmt.Sprintf("NPU-%d", source)

		if affinity != "" && affinity != "-" {
			point := Gauge("npu_device_cpu_affinity", "count", 1, map[string]string{
				"device": device, "cpus": affinity,
			})
			point.Source = "npu-smi"
			point.Device = device
			points = append(points, point)
		}

		for peer, cell := range cells {
			if cell == "X" || cell == "" {
				continue // self
			}
			point := Gauge("npu_topology_link", "count", 1, map[string]string{
				"device": device,
				"peer":   fmt.Sprintf("NPU-%d", peer),
				"link":   cell,
			})
			point.Source = "npu-smi"
			point.Device = device
			points = append(points, point)
		}
	}
	if len(points) == 0 {
		return nil, []string{"npu-smi -t topo: no matrix rows parsed"}
	}
	return points, nil
}
