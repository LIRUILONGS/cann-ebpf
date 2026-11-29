package export

import (
	"sort"

	"cann-ebpf/internal/metrics"
)

// exportedLabelAllowlist is the bounded set of labels exposed on the scrape
// endpoint.
//
// Raw metrics carry forensic dimensions -- tid, fd, cgroup, signature -- which
// are essential in the JSONL but explode the series count: one 75s run produced
// ~47k series and a 14 MB response. Prometheus would reject or choke on that.
// Diagnostics keep the full labels; the scrape shows the aggregate.
var exportedLabelAllowlist = map[string]bool{
	"device":  true,
	"source":  true,
	"lane":    true,
	"core":    true,
	"handler": true,
	"op":      true,
	"cmd":     true,
	"pid":     true,
	"process": true,
	"family":  true,
	"name":    true,
	"kind":    true,
}

// maxExportedSeries caps the response. Beyond this the endpoint returns a single
// truncation marker instead of an unbounded scrape, so a cardinality mistake
// degrades visibly rather than silently timing out.
const maxExportedSeries = 20000

// boundCardinality aggregates points onto the allowlisted label set and keeps
// the newest value per resulting series.
//
// Counters and histograms are summed across the dropped labels (they describe
// the same operation on the same device, split only by thread/fd), gauges take
// the newest sample. This is lossy by design and is why the raw JSONL, not the
// scrape, remains the source of truth for forensics.
func boundCardinality(points []metrics.Point) []metrics.Point {
	type agg struct {
		point    metrics.Point
		latest   int64
		started  bool
		value    float64
		histSum  float64
		histCnt  int64
		histBins []int64
	}

	groups := map[string]*agg{}
	order := make([]string, 0, len(points))

	for _, point := range points {
		labels := map[string]string{}
		for key, value := range point.Labels {
			if exportedLabelAllowlist[key] {
				labels[key] = value
			}
		}
		if point.Device != "" {
			labels["device"] = point.Device
		}
		if point.Source != "" {
			labels["source"] = point.Source
		}
		key := point.Name + "\x00" + labelString(labels)

		current, ok := groups[key]
		if !ok {
			clone := point
			clone.Labels = labels
			current = &agg{point: clone, latest: point.MonoNS, histBins: nil}
			groups[key] = current
			order = append(order, key)
		}

		switch point.Kind {
		case metrics.KindCounter:
			if point.Value == nil {
				continue
			}
			if !current.started {
				current.value = *point.Value
				current.started = true
			} else {
				current.value += *point.Value
			}
		case metrics.KindHistogram:
			if point.Histogram == nil {
				continue
			}
			if current.histBins == nil {
				current.histBins = make([]int64, len(point.Histogram.Buckets))
			}
			// Convert cumulative bucket counts to per-bucket before summing,
			// otherwise adding two snapshots double counts every earlier bucket.
			previous := int64(0)
			for i := range current.histBins {
				if i >= len(point.Histogram.Counts) {
					break
				}
				value := point.Histogram.Counts[i]
				if point.Histogram.Cumulative {
					delta := value - previous
					previous = value
					if delta > 0 {
						current.histBins[i] += delta
					}
					continue
				}
				if value > 0 {
					current.histBins[i] += value
				}
			}
			current.histSum += point.Histogram.Sum
			current.histCnt += point.Histogram.Count
		default:
			if point.Value == nil {
				continue
			}
			if point.MonoNS >= current.latest {
				current.latest = point.MonoNS
				current.value = *point.Value
				current.started = true
			}
		}
	}

	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if groups[keys[i]].point.Name != groups[keys[j]].point.Name {
			return groups[keys[i]].point.Name < groups[keys[j]].point.Name
		}
		return keys[i] < keys[j]
	})

	out := make([]metrics.Point, 0, len(keys))
	for _, key := range keys {
		current := groups[key]
		point := current.point
		switch point.Kind {
		case metrics.KindCounter:
			if !current.started {
				continue
			}
			value := current.value
			point.Value = &value
		case metrics.KindHistogram:
			if current.histBins == nil || current.histCnt == 0 {
				continue
			}
			// Output per-bucket counts; the renderer applies the cumulative
			// form expected by Prometheus.
			point.Histogram = &metrics.Histogram{
				Buckets:    append([]float64(nil), point.Histogram.Buckets...),
				Counts:     append([]int64(nil), current.histBins...),
				Sum:        current.histSum,
				Count:      current.histCnt,
				Cumulative: false,
			}
		default:
			// Gauges keep the newest sampled value; the clone still points at
			// the first sample's value, so it must be written back explicitly.
			if !current.started {
				continue
			}
			value := current.value
			point.Value = &value
		}
		out = append(out, point)
	}
	_ = order
	return out
}
