package report

import (
	"sort"
	"strings"

	"cann-ebpf/internal/metrics"
)

// collapsibleLabels lists per-source labels that identify a sample's origin but
// not what is being measured.
//
// The driver layer records one series per (handler, cmd, tid, fd, cgroup), which
// is right for forensics but explodes the report: one run produced 7502 driver
// series and pushed every other source out of the series budget. Dropping these
// dimensions keeps the measurement (same handler, same command, same card) while
// collapsing the duplicates.
var collapsibleLabels = map[string]map[string]bool{
	"driver-ebpf": {"tid": true, "fd": true, "cgroup": true, "signature": true},
}

// reportSeriesKey mirrors metrics.SeriesKey but drops the collapsible labels for
// sources that opt in. The boolean reports whether any label was dropped, so the
// caller knows it must merge duplicate timestamps.
func reportSeriesKey(point metrics.Point) (string, bool) {
	drop, ok := collapsibleLabels[point.Source]
	if !ok {
		return metrics.SeriesKey(point), false
	}
	kept := make([]string, 0, len(point.Labels))
	dropped := false
	for key, value := range point.Labels {
		if drop[key] {
			dropped = true
			continue
		}
		kept = append(kept, key+"="+value)
	}
	sort.Strings(kept)
	var builder strings.Builder
	builder.WriteString(point.Source)
	builder.WriteByte('|')
	builder.WriteString(point.Device)
	builder.WriteByte('|')
	builder.WriteString(string(point.Kind))
	builder.WriteByte('|')
	builder.WriteString(point.Name)
	for _, entry := range kept {
		builder.WriteByte('|')
		builder.WriteString(entry)
	}
	return builder.String(), dropped
}

// coalescePoints merges samples that share a timestamp after collapsing labels.
//
// Counters are summed: each collapsed series was one thread's cumulative count,
// so the total across threads is the real operation count. Gauges take the
// maximum: a "max across threads" is meaningful where a sum is not.
func coalescePoints(points []metricPoint, kind metrics.Kind) []metricPoint {
	if len(points) < 2 {
		return points
	}
	grouped := make(map[float64]int, len(points))
	out := make([]metricPoint, 0, len(points))
	for _, point := range points {
		if index, seen := grouped[point.T]; seen {
			if kind == metrics.KindGauge {
				if point.V > out[index].V {
					out[index].V = point.V
				}
			} else {
				out[index].V += point.V
			}
			continue
		}
		grouped[point.T] = len(out)
		out = append(out, point)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}
