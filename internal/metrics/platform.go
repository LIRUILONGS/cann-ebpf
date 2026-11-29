package metrics

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// PlatformSource reports the platform identity as a single info metric.
//
// The point is a compatibility matrix, not monitoring: a run's numbers are only
// comparable when the driver, firmware, kernel and architecture match. CANN has
// already been observed to change behaviour between minor versions (msprof --pid
// crashed with exit 139 on 9.0.1 and works on 9.2.0), so the versions must be
// recorded alongside the data rather than assumed.
type PlatformSource struct {
	// Root is the Ascend install root, normally /usr/local/Ascend.
	Root string
	// ProcRoot is the procfs mount point.
	ProcRoot string
	Every    time.Duration
	Deadline time.Duration
	// Cached between collections: the files change when the driver is upgraded,
	// which cannot happen while this process is sampling, so re-reading every
	// interval only adds noise.
	cached map[string]string
}

// NewPlatformSource creates the platform identity source.
func NewPlatformSource(root, procRoot string, interval, timeout time.Duration) *PlatformSource {
	if root == "" {
		root = "/usr/local/Ascend"
	}
	if procRoot == "" {
		procRoot = "/proc"
	}
	if interval <= 0 {
		interval = 60 * time.Second
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &PlatformSource{Root: root, ProcRoot: procRoot, Every: interval, Deadline: timeout}
}

func (s *PlatformSource) Name() string            { return "platform" }
func (s *PlatformSource) Interval() time.Duration { return s.Every }
func (s *PlatformSource) Timeout() time.Duration  { return s.Deadline }

func (s *PlatformSource) Collect(ctx context.Context) ([]Point, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if s.cached == nil {
		s.cached = s.probe()
	}
	labels := map[string]string{}
	for key, value := range s.cached {
		if value != "" {
			labels[key] = value
		}
	}
	if len(labels) == 0 {
		return nil, []string{"platform: no version metadata found under " + s.Root}, nil
	}
	labels["source"] = "platform"
	point := Gauge("npu_platform_info", "count", 1, labels)
	point.Source = "platform"
	point.Device = "host"
	return []Point{point}, nil, nil
}

// probe reads the version metadata that is actually present. Missing files are
// omitted rather than reported as an empty string, so a label's absence means
// "unknown on this host" and never "version 0".
func (s *PlatformSource) probe() map[string]string {
	out := map[string]string{}
	readInfo := func(path string, keys []string) map[string]string {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		values := map[string]string{}
		scanner := bufio.NewScanner(strings.NewReader(string(data)))
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			parts := strings.SplitN(line, "=", 2)
			if len(parts) != 2 {
				continue
			}
			name := strings.ToLower(strings.TrimSpace(parts[0]))
			value := strings.TrimSpace(parts[1])
			for _, want := range keys {
				if name == want && value != "" {
					values[want] = value
				}
			}
		}
		return values
	}

	if v := readInfo(filepath.Join(s.Root, "driver", "version.info"), []string{"version", "ascendhal_version"}); v != nil {
		if v["version"] != "" {
			out["driver_version"] = v["version"]
		}
		if v["ascendhal_version"] != "" {
			out["ascendhal_version"] = v["ascendhal_version"]
		}
	}
	if v := readInfo(filepath.Join(s.Root, "firmware", "version.info"), []string{"version", "package_version"}); v != nil {
		if v["version"] != "" {
			out["firmware_version"] = v["version"]
		}
	}
	if value := s.toolkitVersion(); value != "" {
		out["cann_version"] = value
	}
	if data, err := os.ReadFile(filepath.Join(s.ProcRoot, "sys", "kernel", "osrelease")); err == nil {
		if release := strings.TrimSpace(string(data)); release != "" {
			out["kernel_release"] = release
		}
	}
	out["arch"] = runtime.GOARCH
	return out
}

// toolkitVersion derives the CANN toolkit version from the installed directory
// names (cann-9.2.0). The toolkit has no stable *.info file on this platform.
func (s *PlatformSource) toolkitVersion() string {
	matches, err := filepath.Glob(filepath.Join(s.Root, "cann-*"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	versions := make([]string, 0, len(matches))
	for _, match := range matches {
		base := strings.TrimPrefix(filepath.Base(match), "cann-")
		if base != "" && base != filepath.Base(match) {
			versions = append(versions, base)
		}
	}
	if len(versions) == 0 {
		return ""
	}
	sort.Strings(versions)
	return strings.Join(versions, ",")
}

// PlatformLabels returns the platform identity for embedding in a manifest or
// report header. It never fails: an unreadable host yields an empty map.
func PlatformLabels(root, procRoot string) map[string]string {
	source := NewPlatformSource(root, procRoot, time.Minute, time.Second)
	points, _, err := source.Collect(context.Background())
	if err != nil || len(points) == 0 || points[0].Labels == nil {
		return map[string]string{}
	}
	labels := map[string]string{}
	for key, value := range points[0].Labels {
		if key == "source" {
			continue
		}
		labels[key] = value
	}
	return labels
}
