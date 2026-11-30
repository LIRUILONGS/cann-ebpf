package analytics

import (
	"fmt"
	"sort"
)

// Verdict is a structured, auditable conclusion. It always carries the evidence
// that produced it and the conditions that would falsify it, so a reader can
// disagree with the machine instead of trusting a score.
type Verdict struct {
	Code       string     `json:"code"`
	Severity   string     `json:"severity"` // critical|warning|info
	Summary    string     `json:"summary"`
	Confidence string     `json:"confidence"` // high|medium|low
	Evidence   []Evidence `json:"evidence"`
	// CounterEvidence lists what would overturn this verdict. Empty means the
	// rule has no known alternative explanation, which should be rare.
	CounterEvidence []string `json:"counter_evidence,omitempty"`
}

type Evidence struct {
	Name      string  `json:"name"`
	Value     float64 `json:"value"`
	Threshold float64 `json:"threshold,omitempty"`
	Source    string  `json:"source,omitempty"`
}

const (
	SeverityCritical = "critical"
	SeverityWarning  = "warning"
	SeverityInfo     = "info"
)

// HCCS thresholds. retry/error must stay at zero; a link that is retrying is
// degrading silently otherwise.
const (
	hccsErrorDeltaThreshold = 0
	hccsSkewRatioThreshold  = 2.0
)

// EvaluateHCCS applies the HCCS communication rule (R4).
//
// Two independent checks:
//  1. retry/error counters increased inside the window -> a link is unhealthy.
//     This is a hard signal and is reported at high confidence.
//  2. per-card tx traffic is imbalanced by more than 2x -> a possible
//     communication bottleneck. This is deliberately only medium confidence,
//     because an uneven workload (one rank holding the parameter server, or a
//     rank-0 coordinator) produces exactly the same shape. The counter-evidence
//     states that explicitly.
//
// The baseline is each card's own history (its rate in the same window), not a
// cross-card absolute comparison: lanes legitimately carry different volumes.
func EvaluateHCCS(rows []Row) []Verdict {
	var verdicts []Verdict

	// --- 1. errors ---
	errorEvidence := map[string]Evidence{}
	for _, row := range rows {
		switch row.Metric {
		case "npu_hccs_retry_total", "npu_hccs_error_total":
			if row.Delta <= hccsErrorDeltaThreshold {
				continue
			}
			key := fmt.Sprintf("%s/%s/%s", row.Device, row.Group["lane"], row.Metric)
			errorEvidence[key] = Evidence{
				Name:   key,
				Value:  row.Delta,
				Source: row.Metric,
			}
		}
	}
	if len(errorEvidence) > 0 {
		keys := make([]string, 0, len(errorEvidence))
		for key := range errorEvidence {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		evidence := make([]Evidence, 0, len(keys))
		for _, key := range keys {
			evidence = append(evidence, errorEvidence[key])
		}
		verdicts = append(verdicts, Verdict{
			Code:       "hccs_link_error",
			Severity:   SeverityCritical,
			Summary:    "HCCS 链路出现重传或错误计数增长，应优先排查链路与光模块",
			Confidence: "high",
			Evidence:   evidence,
		})
	}

	// --- 2. traffic skew, baseline = each card's own rate in this window ---
	rates := map[string]float64{}
	for _, row := range rows {
		if row.Metric != "npu_hccs_tx_bytes_total" {
			continue
		}
		if row.Device == "" {
			continue
		}
		rates[row.Device] += row.RateSec
	}
	if len(rates) >= 2 {
		var devices []string
		for device := range rates {
			devices = append(devices, device)
		}
		sort.Strings(devices)
		minDevice, maxDevice := devices[0], devices[0]
		for _, device := range devices {
			if rates[device] < rates[minDevice] {
				minDevice = device
			}
			if rates[device] > rates[maxDevice] {
				maxDevice = device
			}
		}
		lowest, highest := rates[minDevice], rates[maxDevice]
		if lowest > 0 && highest/lowest >= hccsSkewRatioThreshold {
			verdicts = append(verdicts, Verdict{
				Code:       "hccs_traffic_skew",
				Severity:   SeverityWarning,
				Summary:    fmt.Sprintf("卡间 HCCS 发送速率相差 %.1f 倍（%s 最低、%s 最高）", highest/lowest, minDevice, maxDevice),
				Confidence: "medium",
				Evidence: []Evidence{
					{Name: "rate." + maxDevice, Value: highest, Source: "npu_hccs_tx_bytes_total"},
					{Name: "rate." + minDevice, Value: lowest, Source: "npu_hccs_tx_bytes_total"},
					{Name: "skew_ratio", Value: highest / lowest, Threshold: hccsSkewRatioThreshold},
				},
				CounterEvidence: []string{
					"各卡承担的角色不同（如 0 卡承担协调、某些 rank 只做接收），本身就会产生 2 倍以上差异；需结合业务拓扑确认后再判定为瓶颈",
					"单窗口的速率可能受一次大 batch 影响；应在连续 3 个窗口都成立时再采信",
				},
			})
		}
	}
	return verdicts
}

// EvaluateCounters flags counters that reset inside the window: the aggregated
// delta for that window is not comparable with its neighbours, and silently
// treating it as a normal drop would produce a false "traffic fell to zero".
func EvaluateCounters(rows []Row) []Verdict {
	var resets []Evidence
	for _, row := range rows {
		if row.Resets == 0 {
			continue
		}
		resets = append(resets, Evidence{
			Name:   fmt.Sprintf("%s/%s", row.Metric, row.Device),
			Value:  float64(row.Resets),
			Source: row.Metric,
		})
	}
	if len(resets) == 0 {
		return nil
	}
	return []Verdict{{
		Code:       "counter_reset",
		Severity:   SeverityInfo,
		Summary:    "窗口内有计数器归零（进程重启或设备恢复），该窗口的增量不可与相邻窗口直接比较",
		Confidence: "high",
		Evidence:   resets,
		CounterEvidence: []string{
			"若同一时刻 spans 也中断，则更可能是采集中断而非业务重启",
		},
	}}
}

// Evaluate runs every rule and returns the verdicts ordered by severity.
func Evaluate(rows []Row) []Verdict {
	verdicts := append(EvaluateHCCS(rows), EvaluateCounters(rows)...)
	verdicts = append(verdicts, EvaluateStall(rows)...)
	verdicts = append(verdicts, EvaluateDeviceUtilization(rows)...)
	rank := map[string]int{SeverityCritical: 0, SeverityWarning: 1, SeverityInfo: 2}
	sort.SliceStable(verdicts, func(i, j int) bool {
		if rank[verdicts[i].Severity] != rank[verdicts[j].Severity] {
			return rank[verdicts[i].Severity] < rank[verdicts[j].Severity]
		}
		return verdicts[i].Code < verdicts[j].Code
	})
	return verdicts
}

// stallMinCoverageS is the observation span below which a zero token delta is
// not yet meaningful.
const stallMinCoverageS = 15.0

// EvaluateStall detects an engine that reports work in flight but produces no
// tokens.
//
// Observed in production: requests_running stayed at 30 while
// generated_tokens_total did not advance for 15s, no submit-class host call was
// issued, and the compute pipes idled. That is a stall, not slow inference, and
// it is the one shape a utilization dashboard cannot distinguish from "idle
// because nothing to do".
func EvaluateStall(rows []Row) []Verdict {
	var running float64
	var tokenDelta float64
	var coverageS float64
	for _, row := range rows {
		windowS := float64(row.WindowEndNS-row.WindowStartNS) / 1e9
		if windowS > coverageS {
			coverageS = windowS
		}
		switch row.Metric {
		case "orinfer_requests_running":
			if v, ok := row.Percentiles["p50"]; ok && v > running {
				running = v
			}
			if row.Max > running {
				running = row.Max
			}
		case "orinfer_generated_tokens_total":
			tokenDelta += row.Delta
		}
	}
	if running <= 0 || tokenDelta > 0 || coverageS < stallMinCoverageS {
		return nil
	}
	return []Verdict{{
		Code:       "engine_stalled",
		Severity:   SeverityCritical,
		Summary:    fmt.Sprintf("引擎报告 %.0f 个请求在跑，但 %.0fs 内没有产出任何 token", running, coverageS),
		Confidence: "high",
		Evidence: []Evidence{
			{Name: "requests_running", Value: running},
			{Name: "generated_tokens_delta", Value: tokenDelta},
			{Name: "coverage_seconds", Value: coverageS, Threshold: stallMinCoverageS},
		},
		CounterEvidence: []string{
			"若这些请求都处于极长的 prefill 阶段且未进入 decode，token 计数本就不会增长；需用 prompt_tokens 增量排除",
			"若 generated_tokens_total 只在请求完成时才累加，则长请求期间为 0 属正常；该口径需按服务实现确认",
		},
	}}
}
