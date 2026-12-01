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
	verdicts = append(verdicts, EvaluateIOVA(rows)...)
	rank := map[string]int{SeverityCritical: 0, SeverityWarning: 1, SeverityInfo: 2}
	sort.SliceStable(verdicts, func(i, j int) bool {
		if rank[verdicts[i].Severity] != rank[verdicts[j].Severity] {
			return rank[verdicts[i].Severity] < rank[verdicts[j].Severity]
		}
		return verdicts[i].Code < verdicts[j].Code
	})
	return verdicts
}

// IOVA amplification thresholds. These encode the shape measured on a real
// 910B2 host: 91% of copies under 1KB, roughly one IOVA allocation per copy, and
// a cache that never hits. Each threshold is deliberately lenient so the rule
// does not fire on a merely busy machine.
const (
	iovaSmallPkgRatioThreshold = 0.80 // >80% of copies are under 1KB
	iovaMapPerMemcpyThreshold  = 0.80 // >=0.8 IOVA allocs per copy
	iovaRCacheHitThreshold     = 0.10 // <10% of rcache lookups hit
	iovaReleaseMinAllocRate    = 1000 // allocations/sec that make "zero frees" meaningful
)

// EvaluateIOVA reports the two IOVA pathologies seen in production:
//
//	E1 iova_smallpkg_amplification: the workload copies tiny buffers, each one
//	   still costs a full-page IOVA allocation, and the rcache misses every time.
//	E2 iova_release_anomaly: IOVA space is allocated at a high rate but the
//	   fast-path free never runs, so the per-CPU magazine can never refill.
//
// Both need more than one signal because any one is explainable on its own: a
// cache can miss simply because it just started, and a workload can genuinely
// allocate without freeing until it exits.
func EvaluateIOVA(rows []Row) []Verdict {
	var verdicts []Verdict

	// --- gather per-metric rates; group labels distinguish sub-signals ---
	var (
		smallPkgRatio  float64
		haveSmallPkg   bool
		memcpyRate     float64
		iovaAllocRate  float64
		mapRate        float64
		rcacheGetRate  float64
		rcacheMissRate float64
		fastAllocRate  float64
		fastFreeRate   float64
		slowFreeRate   float64
	)
	for _, row := range rows {
		switch row.Metric {
		case "npu_memcpy_small_pkg_ratio":
			smallPkgRatio += row.Mean
			haveSmallPkg = true
		case "npu_memcpy_ops_total":
			memcpyRate += row.RateSec
		case "npu_iova_alloc_ops_total":
			iovaAllocRate += row.RateSec
		case "npu_dma_map_ops_total":
			mapRate += row.RateSec
		case "npu_iova_rcache_get_total":
			rcacheGetRate += row.RateSec
		case "npu_iova_rcache_miss_total":
			rcacheMissRate += row.RateSec
		case "npu_iova_fastpath_total":
			fastAllocRate += row.RateSec
		case "npu_iova_free_total":
			switch row.Group["path"] {
			case "fast":
				fastFreeRate += row.RateSec
			case "slow":
				slowFreeRate += row.RateSec
			default:
				fastFreeRate += row.RateSec
			}
		}
	}

	// --- E1: small packets + one alloc per copy + a cache that never hits ---
	if haveSmallPkg && memcpyRate > 0 && smallPkgRatio > iovaSmallPkgRatioThreshold {
		mapPerMemcpy := 0.0
		switch {
		case mapRate > 0:
			mapPerMemcpy = mapRate / memcpyRate
		case iovaAllocRate > 0:
			mapPerMemcpy = iovaAllocRate / memcpyRate
		}
		hitRatio := 1.0
		if rcacheGetRate > 0 {
			hitRatio = 1 - rcacheMissRate/rcacheGetRate
		}
		if mapPerMemcpy >= iovaMapPerMemcpyThreshold && hitRatio < iovaRCacheHitThreshold {
			evidence := []Evidence{
				{Name: "small_pkg_ratio", Value: smallPkgRatio, Threshold: iovaSmallPkgRatioThreshold},
				{Name: "iova_alloc_per_memcpy", Value: mapPerMemcpy, Threshold: iovaMapPerMemcpyThreshold},
				{Name: "rcache_hit_ratio", Value: hitRatio, Threshold: iovaRCacheHitThreshold},
				{Name: "memcpy_rate_per_sec", Value: memcpyRate, Source: "npu_memcpy_ops_total"},
				{Name: "iova_alloc_rate_per_sec", Value: iovaAllocRate, Source: "npu_iova_alloc_ops_total"},
			}
			if rcacheGetRate > 0 {
				evidence = append(evidence,
					Evidence{Name: "rcache_get_rate_per_sec", Value: rcacheGetRate, Source: "npu_iova_rcache_get_total"},
					Evidence{Name: "rcache_miss_rate_per_sec", Value: rcacheMissRate, Source: "npu_iova_rcache_miss_total"},
				)
			}
			verdicts = append(verdicts, Verdict{
				Code:     "iova_smallpkg_amplification",
				Severity: SeverityWarning,
				Summary: fmt.Sprintf("IOMMU 小包放大：%.0f%% 的 memcpy 小于 1KB，每次拷贝触发 %.2f 次 IOVA 分配（4KB 页），rcache 命中率仅 %.1f%%",
					smallPkgRatio*100, mapPerMemcpy, hitRatio*100),
				Confidence: "high",
				Evidence:   evidence,
				CounterEvidence: []string{
					"若业务本身就在搬大块（如整模型加载），小包占比会自然降低；本结论只在窗口内持续以推理/小张量为负载时成立",
					"rcache 命中率在进程刚启动的冷窗口内必然为 0，需确认窗口长度超过一次完整的缓存预热",
					"若 memcpy 计数包含 D2D 本机拷贝，D2D 通常不需要 IOMMU 映射，比值会被高估；应用 kind 标签拆分后复核",
				},
			})
		}
	}

	// --- E2: allocated at a real rate, never released via the fast path ---
	if fastAllocRate >= iovaReleaseMinAllocRate {
		totalFreeRate := fastFreeRate + slowFreeRate
		// A release ratio below 5% with a meaningful allocation rate means the
		// magazine cannot be refilled; zero frees is the same condition at its
		// extreme and is deliberately not treated as a different verdict.
		if totalFreeRate < fastAllocRate*0.05 {
			verdicts = append(verdicts, Verdict{
				Code:     "iova_release_anomaly",
				Severity: SeverityWarning,
				Summary: fmt.Sprintf("IOVA 只分配不释放：快路径每秒分配 %.0f 次，而 free_iova_fast=%.0f/s、free_iova=%.0f/s，magazine 无法回填",
					fastAllocRate, fastFreeRate, slowFreeRate),
				Confidence: "medium",
				Evidence: []Evidence{
					{Name: "alloc_iova_fast_rate_per_sec", Value: fastAllocRate, Threshold: iovaReleaseMinAllocRate},
					{Name: "free_iova_fast_rate_per_sec", Value: fastFreeRate},
					{Name: "free_iova_rate_per_sec", Value: slowFreeRate},
					{Name: "release_ratio", Value: totalFreeRate / fastAllocRate},
				},
				CounterEvidence: []string{
					"若被映射的缓冲区在窗口内从未解映射（长生命周期 DMA 缓冲、常驻显存池），则分配多于释放完全正常；需结合 npu_svm_map_bytes_total 判断是否池化",
					"窗口过短时，释放可能发生在窗口结束之后；应把窗口延长到一个完整的请求周期至少 3 次后再判定",
					"probe 漏采 kretprobe 的 return 也会表现为 free=0；应先用 npu_mem_observability_ok 确认探针健康",
				},
			})
		}
	}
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
