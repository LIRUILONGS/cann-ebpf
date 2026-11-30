package diagnose

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// ProbeStatsSchema is the on-disk contract for probe_stats.json.
const ProbeStatsSchema = "cann.probe_stats.v1"

// ProbeStat is one function's counters as counted inside the BPF probe.
//
// Entries is unaffected by sampling and duration filters, which is exactly why
// it matters: with the orinfer profile 2.15M launches produced 2 spans, so span
// counts cannot tell an idle device from a saturated submission path.
type ProbeStat struct {
	Function string `json:"function"`
	Category string `json:"category"`
	Entries  uint64 `json:"entries"`
	Exits    uint64 `json:"exits"`
	Emitted  uint64 `json:"emitted"`
	Filtered uint64 `json:"filtered"`
	Disabled uint64 `json:"disabled"`
}

type probeStatsFile struct {
	Schema string      `json:"schema"`
	Rows   []ProbeStat `json:"rows"`
}

// launchFunctions are the APIs that submit work to the device. aclrt and rts are
// two layers of the same call, so they are counted separately and the verdict
// reports the larger of the two rather than their sum.
var launchFunctions = map[string]bool{
	"aclrtLaunchKernelWithHostArgs": true,
	"rtsLaunchKernelWithHostArgs":   true,
	"aclrtLaunchKernel":             true,
	"rtKernelLaunch":                true,
	"rtKernelLaunchWithFlagV2":      true,
	"aclmdlRIExecuteAsync":          true,
	"rtModelExecute":                true,
}

// loadProbeStats reads probe_stats.json from a run directory. A missing file is
// not an error: runs collected before this artifact existed simply cannot
// support launch-rate conclusions.
func loadProbeStats(path string) ([]ProbeStat, bool) {
	candidates := []string{path}
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		candidates = []string{filepath.Join(filepath.Dir(path), "probe_stats.json")}
	} else {
		candidates = []string{filepath.Join(path, "probe_stats.json")}
	}
	for _, candidate := range candidates {
		raw, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		var file probeStatsFile
		if err := json.Unmarshal(raw, &file); err != nil {
			continue
		}
		if file.Schema != ProbeStatsSchema {
			continue
		}
		return file.Rows, true
	}
	return nil, false
}

// launchStormPerSecond is the submission rate above which the device is being
// fed faster than it can usefully execute. Measured on 910B2 under Orinfer:
// 23,886 launches/s while the compute pipes idled well below 50%.
const launchStormPerSecond = 5000.0

// buildProbeStatsVerdicts turns raw probe counters into a conclusion about the
// submission path.
func buildProbeStatsVerdicts(rows []ProbeStat, windowNS int64) []Verdict {
	if len(rows) == 0 || windowNS <= 0 {
		return nil
	}
	seconds := float64(windowNS) / 1e9
	best := ProbeStat{}
	launchTotal := uint64(0)
	for _, row := range rows {
		if !launchFunctions[row.Function] {
			continue
		}
		launchTotal += row.Entries
		// aclrt* and rts* are layered, so track the single busiest function as
		// the true rate instead of summing both layers.
		if row.Entries > best.Entries {
			best = row
		}
	}
	if best.Entries == 0 || seconds <= 0 {
		return nil
	}
	rate := float64(best.Entries) / seconds
	if rate < launchStormPerSecond {
		return nil
	}
	top := make([]string, 0, 4)
	sorted := append([]ProbeStat(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Entries > sorted[j].Entries })
	for _, row := range sorted {
		if len(top) >= 4 {
			break
		}
		top = append(top, fmt.Sprintf("%s=%d (emitted %d)", row.Function, row.Entries, row.Emitted))
	}
	return []Verdict{{
		Verdict: "launch_storm",
		Reason: fmt.Sprintf(
			"提交路径 %.0f 次/秒（%s 共 %d 次 / %.0fs），而采样后仅保留 %d 条 span："+
				"设备被海量小任务填满，单次任务的有效计算很小，算力利用率因此上不去",
			rate, best.Function, best.Entries, seconds, best.Emitted),
		Confidence: 0.75,
		Evidence:   top,
	}}
}
