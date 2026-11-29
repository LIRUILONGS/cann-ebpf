package main

import "testing"

func TestParsePercentiles(t *testing.T) {
	got, err := parsePercentiles("50,95,99,99.9")
	if err != nil {
		t.Fatal(err)
	}
	want := []float64{0.5, 0.95, 0.99, 0.999}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if diff := got[i] - want[i]; diff > 1e-12 || diff < -1e-12 {
			t.Fatalf("index %d = %v, want %v", i, got[i], want[i])
		}
	}

	for _, bad := range []string{"0", "100", "-5", "abc", "999"} {
		if _, err := parsePercentiles(bad); err == nil {
			t.Errorf("parsePercentiles(%q) should fail", bad)
		}
	}
	if got, err := parsePercentiles(""); err != nil || got != nil {
		t.Errorf("empty input should yield nil, got %v %v", got, err)
	}
}

func TestParseLabelFilter(t *testing.T) {
	got, err := parseLabelFilter("lane=0,handler=trs_ioctl")
	if err != nil {
		t.Fatal(err)
	}
	if got["lane"] != "0" || got["handler"] != "trs_ioctl" {
		t.Fatalf("got %v", got)
	}
	if _, err := parseLabelFilter("lane"); err == nil {
		t.Fatal("a bare key must be rejected")
	}
}

func TestFormatFloatNeverEmitsNaN(t *testing.T) {
	nan := 0.0
	nan = nan / nan
	if got := formatFloat(nan); got != "" {
		t.Errorf("NaN = %q, want empty", got)
	}
	if got := formatFloat(1.5); got != "1.5" {
		t.Errorf("1.5 = %q", got)
	}
}
