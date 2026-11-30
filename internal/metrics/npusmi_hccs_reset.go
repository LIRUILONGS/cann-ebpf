package metrics

import (
	"fmt"

	"cann-ebpf/internal/hardware"
)

// hccsCounterFields lists the HCCS lane counters that are monotonic in normal
// operation. They are tracked for resets; retry/error are included because a
// decrease there is equally impossible.
var hccsCounterFields = []struct {
	name string
	get  func(hardware.HCCSLane) *int64
}{
	{"npu_hccs_tx_bytes_total", func(l hardware.HCCSLane) *int64 { return l.TXBytes }},
	{"npu_hccs_rx_bytes_total", func(l hardware.HCCSLane) *int64 { return l.RXBytes }},
	{"npu_hccs_tx_packets_total", func(l hardware.HCCSLane) *int64 { return l.TXPackets }},
	{"npu_hccs_rx_packets_total", func(l hardware.HCCSLane) *int64 { return l.RXPackets }},
	{"npu_hccs_retry_total", func(l hardware.HCCSLane) *int64 { return l.Retry }},
	{"npu_hccs_error_total", func(l hardware.HCCSLane) *int64 { return l.Error }},
}

// detectHCCSCounterResets compares each lane counter with the previous sample and
// reports the ones that went backwards.
//
// Measured on 910B2 / driver 25.2.1: an individual lane counter is occasionally
// cleared and then grows again from zero (for example device 3 lane 2 tx_bytes:
// 84.58e9 -> 0.21e9 -> 2.21e9 -> ...). The lane arrays always have seven
// entries and `link lane list` is uniformly "1111", so this is a genuine counter
// reset, not an index shift and not a bad read. A reset makes the delta for that
// interval meaningless, so it is counted explicitly instead of being silently
// folded into a rate.
func (s *NPUSmiHCCSSource) detectHCCSCounterResets(samples []hardware.Sample) []Point {
	if s.lastCounters == nil {
		s.lastCounters = map[string]int64{}
	}
	var points []Point
	for _, sample := range samples {
		device := fmt.Sprintf("NPU-%d", sample.DeviceID)
		for _, lane := range sample.HCCSLanes {
			for _, field := range hccsCounterFields {
				value := field.get(lane)
				if value == nil {
					continue
				}
				key := fmt.Sprintf("%s|%d|%s", device, lane.Lane, field.name)
				previous, seen := s.lastCounters[key]
				s.lastCounters[key] = *value
				if !seen || *value >= previous {
					continue
				}
				point := Counter("npu_hccs_counter_reset_total", "count", 1, map[string]string{
					"device": device,
					"lane":   fmt.Sprintf("%d", lane.Lane),
					"metric": field.name,
				})
				point.Source = "npu-smi"
				point.Device = device
				points = append(points, point)
			}
		}
	}
	return points
}
