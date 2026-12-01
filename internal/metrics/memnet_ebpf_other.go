//go:build !linux

package metrics

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"time"
)

// memNetSourceName is declared in driver_catalog.go (no build tag) because both
// the linux implementation and this stub need it.

// MemNetEBPFSource is the non-Linux stub. It preserves the source contract and
// reports every memory/IOMMU metric as unavailable instead of silently omitting
// it.
//
// This matters more here than almost anywhere else in the tool: on a healthy
// 910B2 host several of these counters are legitimately zero
// (npu_devmm_alloc_pages_total and npu_devmm_alloc_huge_total both stay at 0 at
// steady state). A silently missing series and a real 0 would therefore look
// identical, and "no GPU memory pressure" would be reported for a platform
// where the probe never ran.
type MemNetEBPFSource struct {
	PIDs     []int
	ProcRoot string
	Every    time.Duration
	Deadline time.Duration
}

// NewMemNetEBPFSource creates a stub source. It never attaches anything.
func NewMemNetEBPFSource(pids []int, interval, timeout time.Duration) *MemNetEBPFSource {
	if interval <= 0 {
		interval = time.Second
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &MemNetEBPFSource{PIDs: append([]int(nil), pids...), ProcRoot: "/proc", Every: interval, Deadline: timeout}
}

func (s *MemNetEBPFSource) Name() string            { return memNetSourceName }
func (s *MemNetEBPFSource) Interval() time.Duration { return s.Every }
func (s *MemNetEBPFSource) Timeout() time.Duration  { return s.Deadline }
func (s *MemNetEBPFSource) Close() error            { return nil }

func (s *MemNetEBPFSource) Collect(ctx context.Context) ([]Point, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	reason := fmt.Sprintf("memnet-ebpf requires linux/arm64 (running %s/%s)", runtime.GOOS, runtime.GOARCH)
	info := Gauge("npu_memnet_source_info", "count", 1, map[string]string{
		"status": "unavailable", "reason": reason, "arch": runtime.GOARCH,
		"probes_attached": "0",
		"probes_failed":   strconv.Itoa(len(memNetRequestedMetrics)),
		"pid":             "all", "device": "host", "confidence": "probe",
		// Stated explicitly so an operator reading a flat 0 does not conclude
		// that the device performed no allocations.
		"note": "stub: zero-valued counters mean the probe never ran, not that no allocation happened",
	})
	info.Source = memNetSourceName
	info.Device = "host"
	points := []Point{info}
	for _, name := range memNetRequestedMetrics {
		point := Gauge("npu_memnet_metric_status", "count", 1, map[string]string{
			"metric": name, "status": "unavailable", "reason": reason,
			"pid": "all", "device": "host", "confidence": "probe",
		})
		point.Source = memNetSourceName
		point.Device = "host"
		points = append(points, point)
	}
	return points, []string{"memnet-ebpf: " + reason}, nil
}
