package probes

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"cann-ebpf/internal/config"

	"github.com/cilium/ebpf"
)

const bpfFunctionSlots = 64

type probeConfig struct {
	Enabled       uint32
	SampleRate    uint32
	MinDurationNS uint64
}

type probeStats struct {
	Entries              uint64
	Exits                uint64
	Emitted              uint64
	Filtered             uint64
	RingbufLost          uint64
	MissingInflight      uint64
	Disabled             uint64
	InflightUpdateErrors uint64
}

type rawSpanEvent struct {
	StartNS  uint64
	DurNS    uint64
	PID      uint32
	TID      uint32
	Function uint32
	Flags    uint32
	OffCPUNS uint64
	FutexNS  uint64
	// Size and Kind are only meaningful for the memcpy-family probes
	// (aclrtMemcpyAsync / rtMemcpyAsync); elsewhere they are zero.
	Size     uint64
	Kind     uint32
	Reserved uint32
}

func decodeSpanEvent(sample []byte) (rawSpanEvent, error) {
	var event rawSpanEvent
	if len(sample) != binary.Size(event) {
		return event, fmt.Errorf("event size %d, want %d", len(sample), binary.Size(event))
	}
	if err := binary.Read(bytes.NewReader(sample), binary.LittleEndian, &event); err != nil {
		return event, err
	}
	return event, nil
}

func configureTargetPids(collection *ebpf.Collection, pids []int) error {
	pidMap, ok := collection.Maps["target_pids"]
	if !ok {
		return fmt.Errorf("BPF map target_pids not found")
	}
	value := uint8(1)
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		key := uint32(pid)
		if err := pidMap.Update(key, value, ebpf.UpdateAny); err != nil {
			return fmt.Errorf("update target_pids[%d]: %w", pid, err)
		}
	}
	return nil
}

func configureProbeMaps(collection *ebpf.Collection, profile *config.Document, overrideMinNS uint64) error {
	cfgMap, ok := collection.Maps["probe_cfg"]
	if !ok {
		return fmt.Errorf("BPF map probe_cfg not found")
	}
	for slot := uint32(0); slot < bpfFunctionSlots; slot++ {
		cfg := probeConfig{}
		if fn, ok := functionByID(slot); ok {
			enabled, rate, minNS, _ := probeConfigFor(profile, fn)
			if enabled {
				cfg.Enabled = 1
				cfg.SampleRate = rate
				cfg.MinDurationNS = minNS
				if overrideMinNS > minNS {
					cfg.MinDurationNS = overrideMinNS
				}

			}
		}
		if err := cfgMap.Update(slot, cfg, ebpf.UpdateAny); err != nil {
			return fmt.Errorf("update probe_cfg[%d]: %w", slot, err)
		}
	}
	statsMap, ok := collection.Maps["probe_stats"]
	if !ok {
		return fmt.Errorf("BPF map probe_stats not found")
	}
	for slot := uint32(0); slot < bpfFunctionSlots; slot++ {
		if err := statsMap.Update(slot, probeStats{}, ebpf.UpdateAny); err != nil {
			return fmt.Errorf("reset probe_stats[%d]: %w", slot, err)
		}
	}
	return nil
}

func readProbeStats(collection *ebpf.Collection) (probeStats, error) {
	var total probeStats
	mapRef, ok := collection.Maps["probe_stats"]
	if !ok {
		return total, fmt.Errorf("BPF map probe_stats not found")
	}
	for slot := uint32(0); slot < bpfFunctionSlots; slot++ {
		var stats probeStats
		if err := mapRef.Lookup(slot, &stats); err != nil {
			return total, fmt.Errorf("lookup probe_stats[%d]: %w", slot, err)
		}
		total.Entries += stats.Entries
		total.Exits += stats.Exits
		total.Emitted += stats.Emitted
		total.Filtered += stats.Filtered
		total.RingbufLost += stats.RingbufLost
		total.MissingInflight += stats.MissingInflight
		total.Disabled += stats.Disabled
		total.InflightUpdateErrors += stats.InflightUpdateErrors
	}
	return total, nil
}

// probeStatsBySlot returns per-func_id counters.
//
// The span stream is sampled (the orinfer profile uses sample_rate 64 and
// min_duration_us 500 for submit), so span counts cannot answer "how many
// launches happened". probe_stats counts at the probe itself and is unaffected
// by sampling or duration filters.
func probeStatsBySlot(collection *ebpf.Collection) (map[uint32]probeStats, error) {
	out := map[uint32]probeStats{}
	mapRef, ok := collection.Maps["probe_stats"]
	if !ok {
		return out, fmt.Errorf("BPF map probe_stats not found")
	}
	for slot := uint32(0); slot < bpfFunctionSlots; slot++ {
		var stats probeStats
		if err := mapRef.Lookup(slot, &stats); err != nil {
			return out, fmt.Errorf("lookup probe_stats[%d]: %w", slot, err)
		}
		if stats.Entries == 0 && stats.Exits == 0 && stats.Filtered == 0 {
			continue
		}
		out[slot] = stats
	}
	return out, nil
}

// writeProbeStatsFile dumps per-function probe counters as probe_stats.json.
//
// entries counts every call the probe saw; emitted counts the subset that
// survived sampling/min-duration and became a span. The gap between the two is
// the sampling factor, which is what makes a "0 launches observed" conclusion
// safe to interpret.
func writeProbeStatsFile(dir string, bySlot map[uint32]probeStats, functions []Function) {
	type row struct {
		Function             string `json:"function"`
		Category             string `json:"category"`
		Entries              uint64 `json:"entries"`
		Exits                uint64 `json:"exits"`
		Emitted              uint64 `json:"emitted"`
		Filtered             uint64 `json:"filtered"`
		Disabled             uint64 `json:"disabled"`
		RingbufLost          uint64 `json:"ringbuf_lost"`
		MissingInflight      uint64 `json:"missing_inflight"`
		InflightUpdateErrors uint64 `json:"inflight_update_errors"`
	}
	out := struct {
		Schema string `json:"schema"`
		Rows   []row  `json:"rows"`
	}{Schema: "cann.probe_stats.v1"}
	for _, fn := range functions {
		stats, ok := bySlot[uint32(fn.ID)]
		if !ok {
			continue
		}
		out.Rows = append(out.Rows, row{
			Function: fn.Name, Category: fn.Category,
			Entries: stats.Entries, Exits: stats.Exits, Emitted: stats.Emitted,
			Filtered: stats.Filtered, Disabled: stats.Disabled,
			RingbufLost: stats.RingbufLost, MissingInflight: stats.MissingInflight,
			InflightUpdateErrors: stats.InflightUpdateErrors,
		})
	}
	sort.Slice(out.Rows, func(i, j int) bool { return out.Rows[i].Entries > out.Rows[j].Entries })
	payload, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, "probe_stats.json"), append(payload, '\n'), 0o644)
}
