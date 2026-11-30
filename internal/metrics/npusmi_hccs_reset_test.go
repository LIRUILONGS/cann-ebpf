package metrics

import (
	"context"
	"testing"

	"cann-ebpf/internal/hardware"
)

func laneWith(tx *int64) hardware.HCCSLane { return hardware.HCCSLane{Lane: 2, TXBytes: tx} }

func ptr64(v int64) *int64 { return &v }

// Measured on 910B2: a lane counter is occasionally cleared and then grows from
// zero again. The reset must be counted, not silently folded into a rate.
func TestDetectHCCSCounterResetsCountsBackwardsJump(t *testing.T) {
	src := NewNPUSmiHCCSSource("npu-smi", []int{3}, 30, 60)

	first := src.detectHCCSCounterResets([]hardware.Sample{{
		DeviceID: 3, HCCSLanes: []hardware.HCCSLane{laneWith(ptr64(84_580_048_780))},
	}})
	if len(first) != 0 {
		t.Fatalf("first sample cannot be a reset: %+v", first)
	}

	second := src.detectHCCSCounterResets([]hardware.Sample{{
		DeviceID: 3, HCCSLanes: []hardware.HCCSLane{laneWith(ptr64(211_753_000))},
	}})
	if len(second) != 1 {
		t.Fatalf("want 1 reset point, got %+v", second)
	}
	if second[0].Name != "npu_hccs_counter_reset_total" {
		t.Fatalf("name = %s", second[0].Name)
	}
	if second[0].Labels["device"] != "NPU-3" || second[0].Labels["lane"] != "2" {
		t.Fatalf("labels = %+v", second[0].Labels)
	}

	// Growing again after the reset is not another reset.
	third := src.detectHCCSCounterResets([]hardware.Sample{{
		DeviceID: 3, HCCSLanes: []hardware.HCCSLane{laneWith(ptr64(2_208_945_880))},
	}})
	if len(third) != 0 {
		t.Fatalf("no reset expected after recovery: %+v", third)
	}
}

func TestDetectHCCSCounterResetsIgnoresNilFields(t *testing.T) {
	src := NewNPUSmiHCCSSource("npu-smi", []int{0}, 30, 60)
	if got := src.detectHCCSCounterResets([]hardware.Sample{{DeviceID: 0, HCCSLanes: []hardware.HCCSLane{{Lane: 0}}}}); len(got) != 0 {
		t.Fatalf("nil counters must not produce resets: %+v", got)
	}
}

// The parser must still align lanes by array index: the arrays always have seven
// entries and link lane list is uniformly "1111", so index order is stable and
// there is no identifier to re-key on.
func TestParseNPUSmiHCCSKeepsIndexAlignment(t *testing.T) {
	body := []byte("\thccs lane mode                 : [4 4 4 4 4 4 4]\n" +
		"\thccs link lane list            : [1111 1111 1111 1111 1111 1111 1111]\n" +
		"\thccs link speed                : [224 224 224 224 224 224 224]\n" +
		"\thccs tx packets                : [1 2 3 4 5 6 7]\n" +
		"\thccs tx bytes                  : [10 20 30 40 50 60 70]\n" +
		"\thccs rx packets                : [1 1 1 1 1 1 1]\n" +
		"\thccs rx bytes                  : [9 9 9 9 9 9 9]\n" +
		"\thccs retry count               : [0 0 0 0 0 0 0]\n" +
		"\thccs error count               : [0 0 0 0 0 0 0]\n")
	sample, err := hardware.ParseNPUSmiHCCS(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(sample.HCCSLanes) != 7 {
		t.Fatalf("lanes = %d", len(sample.HCCSLanes))
	}
	for i, lane := range sample.HCCSLanes {
		if lane.Lane != i {
			t.Fatalf("lane %d has index %d", i, lane.Lane)
		}
		if lane.TXBytes == nil || *lane.TXBytes != int64((i+1)*10) {
			t.Fatalf("lane %d tx bytes misaligned: %v", i, lane.TXBytes)
		}
	}
}

var _ = context.Background
