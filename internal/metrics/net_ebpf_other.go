//go:build !linux

package metrics

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"time"
)

// netEBPFSourceName is declared in net_ebpf.go (no build tag) because both the
// linux implementation and this stub need it.

// NetEBPFSource is the non-Linux stub. It preserves the source contract and
// reports every network metric as unavailable instead of silently omitting the
// data: a missing series and an unavailable series must not look the same to a
// consumer, especially when the expected values are all zero anyway.
type NetEBPFSource struct {
	PIDs     []int
	ProcRoot string
	Every    time.Duration
	Deadline time.Duration
}

// NewNetEBPFSource creates a stub source. It never attaches anything.
func NewNetEBPFSource(pids []int, interval, timeout time.Duration) *NetEBPFSource {
	if interval <= 0 {
		interval = time.Second
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &NetEBPFSource{PIDs: append([]int(nil), pids...), ProcRoot: "/proc", Every: interval, Deadline: timeout}
}

func (s *NetEBPFSource) Name() string            { return netEBPFSourceName }
func (s *NetEBPFSource) Interval() time.Duration { return s.Every }
func (s *NetEBPFSource) Timeout() time.Duration  { return s.Deadline }
func (s *NetEBPFSource) Close() error            { return nil }

func (s *NetEBPFSource) Collect(ctx context.Context) ([]Point, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	reason := fmt.Sprintf("net-ebpf requires linux/arm64 (running %s/%s)", runtime.GOOS, runtime.GOARCH)
	info := Gauge("npu_net_source_info", "count", 1, map[string]string{
		"status": "unavailable", "reason": reason, "arch": runtime.GOARCH,
		"probes_attached": "0",
		"device":          "host", "confidence": "probe",
		"note": "non-linux stub: no probe can attach here, so every counter is unavailable rather than zero",
	})
	info.Source = netEBPFSourceName
	info.Device = "host"
	points := []Point{info}
	for _, name := range netRequestedMetrics {
		point := Gauge("npu_net_metric_status", "count", 1, map[string]string{
			"metric": name, "status": "unavailable", "reason": reason,
			"device": "host", "confidence": "probe",
		})
		point.Source = netEBPFSourceName
		point.Device = "host"
		points = append(points, point)
	}
	// probes_failed is reported from the catalog rather than a probe table, so
	// the stub never has to know the linux probe list.
	info.Labels["probes_failed"] = strconv.Itoa(len(netRequestedMetrics))
	return points, []string{"net-ebpf: " + reason}, nil
}
