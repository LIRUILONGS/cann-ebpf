package analyze

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Snapshot is the comparable summary of one run directory: how fast the host
// submitted work, how much of it was sampled into spans, and (when a Prometheus
// sample is supplied) how many tokens it produced.
//
// It exists because an A/B on a serving stack must compare rates against the
// same wall clock; raw entry counts from runs of different length are not
// comparable and quietly mislead.
type Snapshot struct {
	Label string

	DurationS           float64
	LaunchPerSecond     float64
	CollectivePerSecond float64
	MemcpyPerSecond     float64
	ChurnPerSecond      float64
	LaunchFunc          string

	TokensPerSecond float64
	TokensPerLaunch float64
	HasTokens       bool

	TopFunctions []FunctionCount
}

// FunctionCount is one probe counter as counted by the BPF probe.
type FunctionCount struct {
	Function string  `json:"function"`
	Entries  uint64  `json:"entries"`
	Rate     float64 `json:"rate_per_second"`
}

type probeStatsFile struct {
	Schema string `json:"schema"`
	Rows   []struct {
		Function string `json:"function"`
		Category string `json:"category"`
		Entries  uint64 `json:"entries"`
		Emitted  uint64 `json:"emitted"`
	} `json:"rows"`
}

var compareLaunchFunctions = map[string]bool{
	"aclrtLaunchKernelWithHostArgs": true,
	"rtsLaunchKernelWithHostArgs":   true,
	"aclrtLaunchKernel":             true,
	"rtKernelLaunch":                true,
	"rtKernelLaunchWithFlagV2":      true,
	"aclmdlRIExecuteAsync":          true,
	"rtModelExecute":                true,
}

var compareCollectiveFunctions = map[string]bool{
	"HcclAllGather": true, "HcclAllReduce": true, "HcclAlltoAll": true,
	"HcclReduceScatter": true, "HcclBroadcast": true, "HcclSend": true, "HcclRecv": true,
}

var compareChurnFunctions = map[string]bool{
	"aclrtCreateStream": true, "aclrtDestroyStream": true,
	"aclrtCreateEvent": true, "aclrtCreateEventWithFlag": true, "aclrtDestroyEvent": true,
}

var compareMemcpyFunctions = map[string]bool{
	"aclrtMemcpyAsync": true, "rtMemcpyAsync": true,
}

// LoadSnapshot reads probe_stats.json plus the run manifest for the wall-clock
// window. A run without probe_stats cannot be compared and says so.
func LoadSnapshot(label, runDir string) (Snapshot, error) {
	snap := Snapshot{Label: label}
	if snap.DurationS = runDuration(runDir); snap.DurationS <= 0 {
		return snap, fmt.Errorf("%s: run window unknown (manifest.json missing or empty)", label)
	}
	rows, err := readProbeStats(runDir)
	if err != nil {
		return snap, fmt.Errorf("%s: %w", label, err)
	}
	bestLaunch := uint64(0)
	var launches, collectives, churn, memcpy uint64
	for _, row := range rows {
		switch {
		case compareLaunchFunctions[row.Function]:
			// aclrt* and rts* are layered, so take the busiest single function
			// rather than the sum, which would double count every launch.
			if row.Entries > bestLaunch {
				bestLaunch = row.Entries
				snap.LaunchFunc = row.Function
			}
		case compareCollectiveFunctions[row.Function]:
			collectives += row.Entries
		case compareChurnFunctions[row.Function]:
			churn += row.Entries
		case compareMemcpyFunctions[row.Function]:
			memcpy += row.Entries
		}
	}
	launches = bestLaunch
	snap.LaunchPerSecond = float64(launches) / snap.DurationS
	snap.CollectivePerSecond = float64(collectives) / snap.DurationS
	snap.ChurnPerSecond = float64(churn) / snap.DurationS
	snap.MemcpyPerSecond = float64(memcpy) / snap.DurationS
	for _, row := range rows {
		snap.TopFunctions = append(snap.TopFunctions, FunctionCount{
			Function: row.Function, Entries: row.Entries,
			Rate: float64(row.Entries) / snap.DurationS,
		})
	}
	sort.Slice(snap.TopFunctions, func(i, j int) bool {
		return snap.TopFunctions[i].Entries > snap.TopFunctions[j].Entries
	})
	if len(snap.TopFunctions) > 8 {
		snap.TopFunctions = snap.TopFunctions[:8]
	}
	return snap, nil
}

// AttachTokens fills token throughput from a Prometheus sample directory.
//
// The delta is taken across the whole file, so the metric sampling interval does
// not need to match the run window exactly.
func (s *Snapshot) AttachTokens(metricsDir string) error {
	path := filepath.Join(metricsDir, "metrics.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var first, last float64
	var seen bool
	for _, line := range splitLines(raw) {
		var point struct {
			Name  string   `json:"name"`
			Value *float64 `json:"value"`
		}
		if err := json.Unmarshal(line, &point); err != nil || point.Value == nil {
			continue
		}
		if point.Name != "orinfer_generated_tokens_total" {
			continue
		}
		if !seen {
			first = *point.Value
			seen = true
		}
		last = *point.Value
	}
	if !seen {
		return fmt.Errorf("%s: no orinfer_generated_tokens_total samples", metricsDir)
	}
	delta := last - first
	if delta < 0 {
		return fmt.Errorf("%s: generated_tokens_total went backwards, cannot compare", metricsDir)
	}
	s.TokensPerSecond = delta / s.DurationS
	if s.LaunchPerSecond > 0 {
		s.TokensPerLaunch = s.TokensPerSecond / s.LaunchPerSecond
	}
	s.HasTokens = true
	return nil
}
func readProbeStats(runDir string) ([]struct {
	Function string `json:"function"`
	Category string `json:"category"`
	Entries  uint64 `json:"entries"`
	Emitted  uint64 `json:"emitted"`
}, error) {
	raw, err := os.ReadFile(filepath.Join(runDir, "probe_stats.json"))
	if err != nil {
		return nil, fmt.Errorf("probe_stats.json missing (run predates the artifact): %w", err)
	}
	var file probeStatsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse probe_stats.json: %w", err)
	}
	if file.Schema != "cann.probe_stats.v1" {
		return nil, fmt.Errorf("unexpected probe_stats schema %q", file.Schema)
	}
	return file.Rows, nil
}

func runDuration(runDir string) float64 {
	raw, err := os.ReadFile(filepath.Join(runDir, "manifest.json"))
	if err != nil {
		return 0
	}
	var manifest struct {
		StartedAt time.Time `json:"started_at"`
		EndedAt   time.Time `json:"ended_at"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return 0
	}
	if manifest.StartedAt.IsZero() || manifest.EndedAt.IsZero() {
		return 0
	}
	return manifest.EndedAt.Sub(manifest.StartedAt).Seconds()
}

func splitLines(raw []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, b := range raw {
		if b != '\n' {
			continue
		}
		if i > start {
			out = append(out, raw[start:i])
		}
		start = i + 1
	}
	if start < len(raw) {
		out = append(out, raw[start:])
	}
	return out
}

// Compare renders the delta between two snapshots.
func Compare(baseline, candidate Snapshot) []Row {
	row := func(name string, a, b float64, unit string, lowerIsBetter bool) Row {
		r := Row{Metric: name, Baseline: a, Candidate: b, Unit: unit}
		if a != 0 {
			r.Ratio = b / a
		}
		r.LowerIsBetter = lowerIsBetter
		return r
	}
	rows := []Row{
		row("launch/s", baseline.LaunchPerSecond, candidate.LaunchPerSecond, "/s", true),
		row("collective/s", baseline.CollectivePerSecond, candidate.CollectivePerSecond, "/s", true),
		row("memcpy/s", baseline.MemcpyPerSecond, candidate.MemcpyPerSecond, "/s", false),
		row("handle churn/s", baseline.ChurnPerSecond, candidate.ChurnPerSecond, "/s", true),
	}
	if baseline.HasTokens && candidate.HasTokens {
		rows = append(rows,
			row("tokens/s", baseline.TokensPerSecond, candidate.TokensPerSecond, "tok/s", false),
			// Launches per token is the readable form of the same ratio: 58 is
			// immediately interpretable where 0.017 is not.
			row("launches per token", perToken(baseline), perToken(candidate), "launch/tok", true),
		)
	}
	return rows
}

// Row is one comparison line.
type Row struct {
	Metric        string  `json:"metric"`
	Baseline      float64 `json:"baseline"`
	Candidate     float64 `json:"candidate"`
	Unit          string  `json:"unit"`
	Ratio         float64 `json:"ratio"`
	LowerIsBetter bool    `json:"lower_is_better"`
}

// perToken inverts tokens-per-launch, returning 0 when unknown.
func perToken(s Snapshot) float64 {
	if s.TokensPerLaunch <= 0 {
		return 0
	}
	return 1 / s.TokensPerLaunch
}
