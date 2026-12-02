package report

import (
	"strings"
	"testing"
)

func TestSparkline(t *testing.T) {
	if got := Sparkline(nil); got != mdkNA {
		t.Errorf("empty sparkline = %q, want %q", got, mdkNA)
	}

	// A single point cannot express a trend; it must still render one cell
	// rather than an empty string.
	if got := Sparkline([]float64{5}); len([]rune(got)) != 1 {
		t.Errorf("single point = %q, want one rune", got)
	}

	// Flat data must not look like a rising or falling trend.
	flat := Sparkline([]float64{3, 3, 3, 3})
	if strings.ContainsAny(flat, "▁█") {
		t.Errorf("flat sparkline uses an extreme block: %q", flat)
	}

	// Monotonic data should start low and end high.
	rising := []rune(Sparkline([]float64{1, 2, 3, 4, 5, 6, 7, 8}))
	if rising[0] != '▁' || rising[len(rising)-1] != '█' {
		t.Errorf("rising sparkline = %q, want first ▁ and last █", string(rising))
	}

	// A NaN is a gap: it renders as the lowest block, never interpolated.
	gap := []rune(Sparkline([]float64{1, 5, nan(), 5, 1}))
	if gap[2] != '▁' {
		t.Errorf("NaN gap = %q, want lowest block at index 2", string(gap))
	}

	// Long input is capped so a table stays readable.
	long := make([]float64, 500)
	for i := range long {
		long[i] = float64(i)
	}
	if got := len([]rune(Sparkline(long))); got != sparkMaxWidth {
		t.Errorf("long sparkline width = %d, want %d", got, sparkMaxWidth)
	}
}

func nan() float64 {
	var zero float64
	return zero / zero
}

func TestBar(t *testing.T) {
	if got := Bar(0, 10); got != strings.Repeat("░", 10) {
		t.Errorf("Bar(0) = %q", got)
	}
	if got := Bar(1, 10); got != strings.Repeat("█", 10) {
		t.Errorf("Bar(1) = %q", got)
	}
	if got := Bar(0.5, 10); got != strings.Repeat("█", 5)+strings.Repeat("░", 5) {
		t.Errorf("Bar(0.5) = %q", got)
	}
	// Out-of-range input is clamped, not panicked on.
	if got := Bar(5, 10); got != strings.Repeat("█", 10) {
		t.Errorf("Bar(5) clamped = %q", got)
	}
	if got := Bar(-1, 10); got != strings.Repeat("░", 10) {
		t.Errorf("Bar(-1) clamped = %q", got)
	}
	// Width is clamped into the documented range.
	if got := len([]rune(Bar(0.5, 1))); got != 4 {
		t.Errorf("min width = %d, want 4", got)
	}
	if got := len([]rune(Bar(0.5, 999))); got != 40 {
		t.Errorf("max width = %d, want 40", got)
	}
}

func TestBarShare(t *testing.T) {
	got := BarShare(0.625, 8)
	if !strings.Contains(got, "62.5") || !strings.Contains(got, "%") {
		t.Errorf("BarShare missing percentage: %q", got)
	}
	if !strings.Contains(got, strings.Repeat("█", 5)) {
		t.Errorf("BarShare fill wrong: %q", got)
	}
}

func TestBarScale(t *testing.T) {
	if got := barScale([]float64{1, 8, 3}); got != 8 {
		t.Errorf("barScale = %v, want 8", got)
	}
	if got := barScale([]float64{-1, -2}); got != 0 {
		t.Errorf("barScale(negative) = %v, want 0", got)
	}
	if got := barScale(nil); got != 0 {
		t.Errorf("barScale(nil) = %v, want 0", got)
	}
}
