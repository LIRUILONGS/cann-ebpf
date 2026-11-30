package diagnose

import (
	"fmt"
	"sort"
	"strings"

	"cann-ebpf/internal/runlog"
)

// Workload-shape rules.
//
// These answer questions the blocking summary cannot: is the host busy shipping
// bytes instead of computing, is the engine thrashing its own execution
// resources, and is a whole class of submissions simply missing from the window.
// They were added after a production run where requests were "running" while
// aclrtMemcpyAsync executed 2458 times per second and no kernel launch was ever
// observed.
const (
	// memcpyDominatedShare is the share of host API time above which byte
	// movement is called the dominant cost.
	memcpyDominatedShare = 0.50
	// handleChurnPerSecond is the create/destroy rate above which execution
	// resources are considered to be thrashing. Normal steady state on 910B2 was
	// observed below 5/s for a single process.
	handleChurnPerSecond = 50.0
	// minSpansForShape avoids drawing conclusions from a handful of spans.
	minSpansForShape = 50
)

// memcpyFunctions are the APIs whose SizeBytes/MemcpyKind are captured.
var memcpyFunctions = map[string]bool{
	"aclrtMemcpyAsync": true,
	"rtMemcpyAsync":    true,
}

// handleChurnFunctions are the resource create/destroy calls counted as churn.
var handleChurnFunctions = map[string]bool{
	"aclrtCreateStream":        true,
	"aclrtDestroyStream":       true,
	"aclrtCreateEvent":         true,
	"aclrtCreateEventWithFlag": true,
	"aclrtDestroyEvent":        true,
}

// memcpyDirection maps aclrtMemcpyKind to a readable direction. Unknown values
// are reported verbatim rather than guessed.
func memcpyDirection(kind int32) string {
	switch kind {
	case 0:
		return "h2h"
	case 1:
		return "h2d"
	case 2:
		return "d2h"
	case 3:
		return "d2d"
	default:
		return fmt.Sprintf("kind_%d", kind)
	}
}

// buildWorkloadVerdicts derives workload-shape conclusions from the spans.
func buildWorkloadVerdicts(spans []runlog.Span, windowNS int64) []Verdict {
	if len(spans) < minSpansForShape || windowNS <= 0 {
		return nil
	}
	seconds := float64(windowNS) / 1e9

	var totalNS int64
	var memcpyNS int64
	var memcpyBytes int64
	memcpyOps := 0
	byDirection := map[string]string{}
	churn := 0
	submit := 0
	streamCreates := 0

	for _, span := range spans {
		totalNS += span.DurationNS
		switch span.Category {
		case "submit":
			submit++
		}
		if memcpyFunctions[span.Function] {
			memcpyNS += span.DurationNS
			memcpyOps++
			if span.SizeBytes != nil {
				memcpyBytes += *span.SizeBytes
				if span.MemcpyKind != nil {
					dir := memcpyDirection(*span.MemcpyKind)
					byDirection[dir] = dir
				}
			}
		}
		if handleChurnFunctions[span.Function] {
			churn++
		}
		if span.Function == "aclrtCreateStream" {
			streamCreates++
		}
	}

	var verdicts []Verdict

	if totalNS > 0 && float64(memcpyNS)/float64(totalNS) >= memcpyDominatedShare {
		dirs := make([]string, 0, len(byDirection))
		for dir := range byDirection {
			dirs = append(dirs, dir)
		}
		sort.Strings(dirs)
		reason := fmt.Sprintf(
			"memcpy 占 host API 总耗时 %.0f%%（%d 次，%.1f MB），方向 %s：时间花在搬数据而不是下发计算",
			float64(memcpyNS)/float64(totalNS)*100, memcpyOps,
			float64(memcpyBytes)/(1<<20), strings.Join(dirs, "/"))
		if len(dirs) == 0 {
			reason = fmt.Sprintf(
				"memcpy 占 host API 总耗时 %.0f%%（%d 次）：时间花在搬数据而不是下发计算",
				float64(memcpyNS)/float64(totalNS)*100, memcpyOps)
		}
		verdicts = append(verdicts, Verdict{
			Verdict:    "memcpy_dominated",
			Reason:     reason,
			Confidence: 0.7,
			Evidence: []string{
				fmt.Sprintf("memcpy_ns=%d total_ns=%d", memcpyNS, totalNS),
				fmt.Sprintf("memcpy_ops=%d memcpy_bytes=%d", memcpyOps, memcpyBytes),
			},
		})
	}

	if seconds > 0 && float64(churn)/seconds >= handleChurnPerSecond {
		verdicts = append(verdicts, Verdict{
			Verdict: "handle_churn",
			Reason: fmt.Sprintf(
				"执行资源创建/销毁 %.0f 次/秒（%d 次 / %.0fs，其中新建 stream %d 次）：引擎在反复重建 stream/event，通常意味着上一步失败后重试",
				float64(churn)/seconds, churn, seconds, streamCreates),
			Confidence: 0.6,
			Evidence:   []string{fmt.Sprintf("churn=%d window_s=%.1f stream_creates=%d", churn, seconds, streamCreates)},
		})
	}

	if submit == 0 {
		verdicts = append(verdicts, Verdict{
			Verdict: "no_submit_observed",
			Reason: "窗口内没有任何 submit 类调用（aclrtLaunchKernel/rtKernelLaunch/aclrtMemcpyAsync 以外的提交）：" +
				"要么引擎没有下发计算，要么实际发射走了未覆盖的路径（例如 --graph full 的图执行 API）。" +
				"该结论只说明“没有观察到”，不等于“没有发生”。",
			Confidence: 0.5,
			Evidence:   []string{fmt.Sprintf("submit_spans=0 total_spans=%d", len(spans))},
		})
	}

	return verdicts
}
