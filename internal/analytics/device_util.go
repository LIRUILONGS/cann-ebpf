package analytics

import (
	"fmt"
	"sort"
)

// devicePipeMetrics are the per-core msprof pipe-occupancy series. Each is a
// ratio in [0,1]: the share of core cycles the pipe was busy.
var devicePipeMetrics = map[string]string{
	"npu_ai_core_mac_ratio":         "cube mac",
	"npu_ai_core_mte1_ratio":        "cube mte1",
	"npu_ai_core_mte2_ratio":        "cube mte2",
	"npu_ai_core_scalar_ratio":      "cube scalar",
	"npu_ai_core_fixpipe_ratio":     "cube fixpipe",
	"npu_ai_vector_core_vec_ratio":  "vector vec",
	"npu_ai_vector_core_mte3_ratio": "vector mte3",
}

// pipeUnderutilizedBelow is the busiest-pipe share below which the device is
// considered to be idling rather than blocked on one pipe.
const pipeUnderutilizedBelow = 0.70

// EvaluateDeviceUtilization reports a device that is busy on no pipe at all.
//
// The distinction matters: "mte2 is the busiest pipe" and "mte2 is the
// bottleneck" look similar in a table but lead to opposite actions. Measured on
// 910B2 with Orinfer, mac stayed at 0.10-0.14 and mte2 at 0.53-0.63 while
// throughput varied 23x, and no pipe exceeded 0.63: the kernels were too small to
// fill any pipe, so the fix is operator granularity, not more bandwidth.
func EvaluateDeviceUtilization(rows []Row) []Verdict {
	type peak struct {
		metric string
		label  string
		value  float64
	}
	var peaks []peak
	for _, row := range rows {
		label, ok := devicePipeMetrics[row.Metric]
		if !ok {
			continue
		}
		value := row.Mean
		if p50, ok := row.Percentiles["p50"]; ok {
			value = p50
		}
		peaks = append(peaks, peak{metric: row.Metric, label: label, value: value})
	}
	if len(peaks) < 3 {
		// Without several pipe families this is not a utilization picture.
		return nil
	}
	sort.Slice(peaks, func(i, j int) bool { return peaks[i].value > peaks[j].value })
	busiest := peaks[0]
	if busiest.value >= pipeUnderutilizedBelow {
		return nil
	}
	evidence := make([]Evidence, 0, 4)
	for i := 0; i < len(peaks) && i < 4; i++ {
		evidence = append(evidence, Evidence{Name: peaks[i].metric, Value: peaks[i].value})
	}
	return []Verdict{{
		Code:       "device_pipes_underutilized",
		Severity:   SeverityWarning,
		Summary:    fmt.Sprintf("最忙的 pipe 也只有 %.0f%%（%s）：没有任何 pipe 接近饱和，设备在 kernel 间隙空转", busiest.value*100, busiest.label),
		Confidence: "medium",
		Evidence:   evidence,
		CounterEvidence: []string{
			"msprof 是 sample-based（默认 10Hz×3s 窗口），极短的 kernel 可能被采样低估；但若真是采样问题，各 pipe 不会长期稳定在同一水平",
			"小 batch 下 pipe 利用率天然偏低；需与吞吐无关性一起看（本例吞吐差 23 倍而比例不变，才排除小 batch）",
			"要定位到具体空隙与算子，需要 msprof application profiling（op 级时间线），它要求重启业务进程并由 msprof 接管",
		},
	}}
}
