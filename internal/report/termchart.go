package report

import (
	"math"
	"strings"
)

// Terminal chart primitives for the Markdown report.
//
// Markdown has no charts, but a terminal does: block characters give a readable
// trend and magnitude without any image. These are used first; a PNG is only
// attached when a shape cannot be expressed this way (a 2-D heat map, a flame
// graph), which is what --images exists for.

// sparkBlocks are ordered low to high; the set is one cell wide per sample and
// renders in every monospace font that covers U+2580..U+2588.
var sparkBlocks = []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}

// sparkMaxWidth bounds one sparkline so a wide console table stays aligned.
const sparkMaxWidth = 48

// Sparkline renders a numeric series as block characters. Empty or all-NaN
// input yields "—": a flat line would claim data that is not there.
//
// Values keep their order; NaNs (missing samples) are drawn as a gap using the
// lowest block, so a dropout is visible instead of silently interpolated.
func Sparkline(values []float64) string {
	if len(values) == 0 {
		return mdkNA
	}
	vals := values
	if len(vals) > sparkMaxWidth {
		// Even stride keeps the overall shape and the first/last sample.
		stride := float64(len(vals)) / float64(sparkMaxWidth)
		sampled := make([]float64, 0, sparkMaxWidth)
		for i := 0; i < sparkMaxWidth; i++ {
			idx := int(math.Round(float64(i) * stride))
			if idx >= len(vals) {
				idx = len(vals) - 1
			}
			sampled = append(sampled, vals[idx])
		}
		vals = sampled
	}

	min, max := math.Inf(1), math.Inf(-1)
	seen := 0
	for _, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		seen++
		min = math.Min(min, v)
		max = math.Max(max, v)
	}
	if seen == 0 {
		return mdkNA
	}

	var b strings.Builder
	span := max - min
	for _, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			b.WriteRune(sparkBlocks[0])
			continue
		}
		if span == 0 {
			b.WriteRune(sparkBlocks[len(sparkBlocks)/2])
			continue
		}
		pos := (v - min) / span
		idx := int(math.Round(pos * float64(len(sparkBlocks)-1)))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sparkBlocks) {
			idx = len(sparkBlocks) - 1
		}
		b.WriteRune(sparkBlocks[idx])
	}
	return b.String()
}

// SparklineOfSeries flattens a columnar series to the values Sparkline needs.
func SparklineOfSeries(series MetricSeries) string {
	return Sparkline(series.V)
}

// Bar renders one proportion as blocks: filled for the value, light shade for
// the remainder. frac is clamped to [0,1]; width is clamped to [4,40].
func Bar(frac float64, width int) string {
	if width < 4 {
		width = 4
	}
	if width > 40 {
		width = 40
	}
	if math.IsNaN(frac) || frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	filled := int(math.Round(frac * float64(width)))
	if filled > width {
		filled = width
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

// BarShare renders a bar plus its percentage, e.g. "████░░ 62%".
func BarShare(frac float64, width int) string {
	return Bar(frac, width) + " " + mdkNumber(frac*100) + "%"
}

// barScale returns the denominator for "share of the largest row", so the
// biggest row always fills the bar and the others are comparable to it. It
// returns 0 when no positive value exists.
func barScale(values []float64) float64 {
	max := 0.0
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if v > max {
			max = v
		}
	}
	return max
}
