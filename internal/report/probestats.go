package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// ProbeStatRow is one function's counters as counted inside the BPF probe.
//
// It is separate from span aggregates on purpose: submit probes run with
// sample_rate 64 and min_duration_us 500 in the orinfer profile, so a run with
// 2.15M launches produced 2 spans. Showing span counts as "how often this was
// called" would understate it by five orders of magnitude.
type ProbeStatRow struct {
	Function string  `json:"function"`
	Category string  `json:"category"`
	Entries  uint64  `json:"entries"`
	Emitted  uint64  `json:"emitted"`
	Filtered uint64  `json:"filtered"`
	Rate     float64 `json:"rate_per_second"`
}

func loadProbeStats(directory string) ([]ProbeStatRow, float64) {
	if directory == "" {
		return nil, 0
	}
	window := 0.0
	if manifest, err := os.ReadFile(filepath.Join(directory, "manifest.json")); err == nil {
		var m struct {
			StartedAt string `json:"started_at"`
			EndedAt   string `json:"ended_at"`
		}
		if json.Unmarshal(manifest, &m) == nil {
			window = manifestWindowSeconds(m.StartedAt, m.EndedAt)
		}
	}
	raw, err := os.ReadFile(filepath.Join(directory, "probe_stats.json"))
	if err != nil {
		return nil, window
	}
	var file struct {
		Schema string `json:"schema"`
		Rows   []struct {
			Function string `json:"function"`
			Category string `json:"category"`
			Entries  uint64 `json:"entries"`
			Emitted  uint64 `json:"emitted"`
			Filtered uint64 `json:"filtered"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &file); err != nil || file.Schema != "cann.probe_stats.v1" {
		return nil, window
	}
	out := make([]ProbeStatRow, 0, len(file.Rows))
	for _, row := range file.Rows {
		stat := ProbeStatRow{
			Function: row.Function, Category: row.Category,
			Entries: row.Entries, Emitted: row.Emitted, Filtered: row.Filtered,
		}
		if window > 0 {
			stat.Rate = float64(row.Entries) / window
		}
		out = append(out, stat)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Entries > out[j].Entries })
	// No truncation here: the table is the place where a low-volume probe has to
	// stay visible (aclrtMemsetAsync at ~4k calls sorts far below the memcpy
	// millions). The chart keeps its own Top-N window.
	return out, window
}

// manifestWindowSeconds returns the run length in seconds, or 0 when either
// timestamp is missing. Rates are meaningless without it, so callers treat 0 as
// "do not show rates".
func manifestWindowSeconds(start, end string) float64 {
	if start == "" || end == "" {
		return 0
	}
	startTime, startErr := time.Parse(time.RFC3339, start)
	endTime, endErr := time.Parse(time.RFC3339, end)
	if startErr != nil || endErr != nil {
		return 0
	}
	seconds := endTime.Sub(startTime).Seconds()
	if seconds <= 0 {
		return 0
	}
	return seconds
}
