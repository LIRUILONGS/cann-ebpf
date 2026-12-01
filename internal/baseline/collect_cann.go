package baseline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Ascend toolkit locations are not fixed: an install may be the plain
// /usr/local/Ascend/ascend-toolkit/latest symlink, may keep versioned
// directories under latest/, or may live wherever ASCEND_HOME points. All
// candidates are relative to Options.RootPrefix so tests can use a fixture tree.
const cannToolkitPath = "/usr/local/Ascend/ascend-toolkit"

// collectCANN fills the Ascend software stack versions.
//
// The toolkit version comes from a version.cfg file. Driver and firmware
// versions are only exposed by the npu-smi banner, which collectNPU normally
// already parsed; this function re-runs the tool only when the NPU collector did
// not run at all (for example a direct unit test).
func collectCANN(ctx context.Context, opts *Options, b *Baseline) {
	cann := &b.CANN
	home, versionFile, data := cannFindVersionFile(opts.RootPrefix)

	toolkitFound := false
	if versionFile != "" {
		// Record where the stack was found even when the file cannot be parsed:
		// "the file exists but has no version key" is a fact worth reporting.
		cann.AscendHome = home
		cann.VersionFile = versionFile
		if info, err := ParseVersionCfg(data); err == nil {
			cann.ToolkitVersion = info.ToolkitVersion
			toolkitFound = true
		}
	}

	headerContributed := false
	if cann.DriverVersion == "" || cann.FirmwareVersion == "" {
		if header, ok := cannNPUHeader(ctx, opts, b); ok {
			if cann.DriverVersion == "" && header.DriverVersion != "" {
				cann.DriverVersion = header.DriverVersion
				headerContributed = true
			}
			if cann.FirmwareVersion == "" && header.FirmwareVersion != "" {
				cann.FirmwareVersion = header.FirmwareVersion
				headerContributed = true
			}
		}
	}

	// The npu-smi banner prints only the tool version on many installs, so the
	// driver and firmware packages are also read from their install trees. This
	// is the normal path on a bare-metal host (no toolkit, driver present).
	driverFile := ""
	if cann.DriverVersion == "" {
		for _, rel := range []string{
			"/usr/local/Ascend/driver/version.info",
			"/usr/local/Ascend/latest/driver/version.info",
		} {
			p := cannJoinRoot(opts.RootPrefix, rel)
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			if v := cannCfgValue(data, "version", "driver_version"); v != "" {
				cann.DriverVersion = v
				driverFile = p
				break
			}
		}
	}
	firmwareFile := ""
	if cann.FirmwareVersion == "" {
		for _, rel := range []string{
			"/usr/local/Ascend/firmware/version.info",
			"/usr/local/Ascend/latest/firmware/version.info",
		} {
			p := cannJoinRoot(opts.RootPrefix, rel)
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			if v := cannCfgValue(data, "version", "firmware_version"); v != "" {
				cann.FirmwareVersion = v
				firmwareFile = p
				break
			}
		}
	}
	if cann.AscendHome == "" {
		// Even without a toolkit version.cfg the install root is useful context.
		for _, rel := range []string{"/usr/local/Ascend", "/usr/local/Ascend/latest"} {
			p := cannJoinRoot(opts.RootPrefix, rel)
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				cann.AscendHome = p
				break
			}
		}
	}

	// Provenance: name every source that actually contributed a value.
	var sources []string
	if toolkitFound {
		sources = append(sources, "version.cfg")
	}
	if driverFile != "" {
		sources = append(sources, "driver/version.info")
	}
	if firmwareFile != "" {
		sources = append(sources, "firmware/version.info")
	}
	if headerContributed {
		sources = append(sources, npuSmiTool)
	}
	cann.Source = strings.Join(sources, "+")

	// Report what is missing. A bare-metal host normally has the driver and
	// firmware packages but no CANN toolkit: that is a partial result, reported
	// per field. When nothing at all was found, one section entry is enough.
	nothingFound := !toolkitFound && versionFile == "" && driverFile == "" && firmwareFile == "" &&
		cann.DriverVersion == "" && cann.FirmwareVersion == ""
	if nothingFound {
		b.unavailable("cann", "", "未找到 Ascend 软件栈版本信息：已查找 "+cannSearchSummary(opts.RootPrefix))
	} else {
		switch {
		case !toolkitFound && versionFile == "":
			b.unavailable("cann", "toolkit_version",
				"未找到 CANN toolkit 版本文件：已查找 "+cannSearchSummary(opts.RootPrefix))
		case !toolkitFound:
			b.unavailable("cann", "toolkit_version",
				"版本文件 "+versionFile+" 中没有 version / ascend_toolkit_version 键")
		}
		if cann.DriverVersion == "" {
			b.unavailable("cann", "driver_version",
				"npu-smi 输出中没有驱动版本，且未读到 /usr/local/Ascend/driver/version.info")
		}
		if cann.FirmwareVersion == "" {
			b.unavailable("cann", "firmware_version",
				"npu-smi 输出中没有 NPU 固件版本，且未读到 /usr/local/Ascend/firmware/version.info")
		}
	}
}

// cannCfgValue returns the first value whose key matches one of keys, using the
// same key=value rules as ParseVersionCfg.
func cannCfgValue(data []byte, keys ...string) string {
	want := map[string]struct{}{}
	for _, k := range keys {
		want[strings.ToLower(k)] = struct{}{}
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		key, value, ok := cannSplitCfgLine(rawLine)
		if !ok {
			continue
		}
		if _, hit := want[strings.ToLower(key)]; !hit {
			continue
		}
		if cannLooksLikeVersion(value) {
			return value
		}
	}
	return ""
}

// cannNPUHeader reuses the npu-smi banner. When the NPU collector already
// probed the tool, its result (including the versions copied into b.CANN) is
// authoritative and the tool is not executed twice.
func cannNPUHeader(ctx context.Context, opts *Options, b *Baseline) (NPUSmiHeader, bool) {
	if b.NPU.Tool != "" || b.NPU.Reason != "" {
		return NPUSmiHeader{DriverVersion: b.CANN.DriverVersion, FirmwareVersion: b.CANN.FirmwareVersion}, false
	}
	run := opts.Run
	if run == nil {
		run = NewExecRunner()
	}
	out, err := npuSmiCall(ctx, opts, run, "info")
	if err != nil {
		return NPUSmiHeader{}, false
	}
	return ParseNPUSmiHeader(out), true
}

// ParseVersionCfg parses the key=value lines of an Ascend version.cfg. Only the
// toolkit version is taken from this file; commented and blank lines are
// ignored, and a value without a digit is not a version.
func ParseVersionCfg(data []byte) (CANNInfo, error) {
	var info CANNInfo
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "[") {
			continue
		}
		key, value, ok := cannSplitCfgLine(line)
		if !ok {
			continue
		}
		switch npuNormalizeKey(key) {
		case "version", "toolkitversion", "ascendtoolkitversion", "cannversion", "ascendversion":
			if info.ToolkitVersion == "" && cannLooksLikeVersion(value) {
				info.ToolkitVersion = value
			}
		}
	}
	if info.ToolkitVersion == "" {
		return CANNInfo{}, fmt.Errorf("version.cfg: no version key found")
	}
	return info, nil
}

// cannSplitCfgLine splits "key=value" (or "key: value", which some builds use).
func cannSplitCfgLine(line string) (key, value string, ok bool) {
	index := strings.IndexAny(line, "=:：")
	if index <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:index])
	offset := 1
	if line[index] != '=' && line[index] != ':' {
		offset = len("：")
	}
	value = strings.TrimSpace(line[index+offset:])
	if key == "" || value == "" {
		return "", "", false
	}
	return key, value, true
}

// cannLooksLikeVersion rejects prose and placeholders so a stray key such as
// "version=unknown" is not reported as a measured version.
func cannLooksLikeVersion(value string) bool {
	digits := false
	for _, r := range value {
		if r >= '0' && r <= '9' {
			digits = true
			continue
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '.' || r == '_' || r == '-' || r == '+' {
			continue
		}
		return false
	}
	return digits
}

// cannFindVersionFile returns the first readable version.cfg together with the
// Ascend home directory it belongs to. Paths are returned as on-target paths
// (Options.RootPrefix stripped) so the document describes the inspected host,
// not the fixture tree a test used.
func cannFindVersionFile(rootPrefix string) (home, versionFile string, data []byte) {
	for _, candidate := range cannVersionFileCandidates(rootPrefix) {
		content, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		return cannDisplayPath(rootPrefix, filepath.Dir(candidate)),
			cannDisplayPath(rootPrefix, candidate), content
	}
	return "", "", nil
}

// cannVersionFileCandidates lists the known layouts in priority order.
func cannVersionFileCandidates(rootPrefix string) []string {
	candidates := make([]string, 0, 8)
	candidates = append(candidates, cannJoinRoot(rootPrefix, cannToolkitPath+"/latest/version.cfg"))
	// Versioned install directories under latest/, e.g. latest/8.0.RC3/.
	if matches, err := filepath.Glob(cannJoinRoot(rootPrefix, cannToolkitPath+"/latest/*/version.cfg")); err == nil {
		sort.Strings(matches)
		candidates = append(candidates, matches...)
	}
	candidates = append(candidates, cannJoinRoot(rootPrefix, cannToolkitPath+"/version.cfg"))
	// ASCEND_HOME-style variables point at the toolkit prefix itself.
	for _, name := range []string{"ASCEND_TOOLKIT_HOME", "ASCEND_HOME"} {
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			continue
		}
		value = strings.TrimRight(value, "/\\")
		candidates = append(candidates, cannJoinRoot(rootPrefix, value+"/version.cfg"))
	}
	return candidates
}

// cannJoinRoot prepends a fixture root to an absolute on-target path.
func cannJoinRoot(rootPrefix, absolute string) string {
	relative := strings.TrimPrefix(strings.TrimSpace(absolute), "/")
	if strings.TrimSpace(rootPrefix) == "" {
		return filepath.FromSlash("/" + relative)
	}
	return filepath.Join(rootPrefix, filepath.FromSlash(relative))
}

// cannDisplayPath strips the fixture root from a path, always using '/'.
func cannDisplayPath(rootPrefix, path string) string {
	if strings.TrimSpace(rootPrefix) == "" {
		return filepath.ToSlash(path)
	}
	relative, err := filepath.Rel(rootPrefix, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(path)
	}
	return "/" + filepath.ToSlash(relative)
}

// cannSearchSummary describes what was searched, for the unavailable reason.
func cannSearchSummary(rootPrefix string) string {
	shown := make([]string, 0, 4)
	for _, candidate := range cannVersionFileCandidates(rootPrefix) {
		shown = append(shown, cannDisplayPath(rootPrefix, candidate))
	}
	return strings.Join(shown, "、")
}
