package baseline

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseVersionCfg(t *testing.T) {
	cases := []struct {
		name    string
		fixture string
		want    string
		wantErr bool
	}{
		{"plain version key", "cann/toolkit/usr/local/Ascend/ascend-toolkit/latest/version.cfg", "8.0.RC3", false},
		{"alternative keys", "cann/alt-keys-version.cfg", "7.0.0.1", false},
		{"garbage file", "cann/garbage/usr/local/Ascend/ascend-toolkit/latest/version.cfg", "", true},
	}
	for _, testCase := range cases {
		info, err := ParseVersionCfg([]byte(readNPUFixture(t, testCase.fixture)))
		if testCase.wantErr {
			if err == nil {
				t.Errorf("%s: expected an error", testCase.name)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", testCase.name, err)
			continue
		}
		if info.ToolkitVersion != testCase.want {
			t.Errorf("%s: ToolkitVersion = %q, want %q", testCase.name, info.ToolkitVersion, testCase.want)
		}
	}
}

func TestParseVersionCfgMalformed(t *testing.T) {
	// No key at all, a key without a value, and a value that is not a version.
	for _, input := range []string{
		"",
		"\x00\x01\x02 binary",
		"version=",
		"version=unknown",
		"#version=8.0.RC3",
	} {
		if _, err := ParseVersionCfg([]byte(input)); err == nil {
			t.Errorf("input %q: expected an error", npuFirstLine(input))
		}
	}
	// A padded real file must still parse.
	info, err := ParseVersionCfg([]byte("  version = 5.0.1  \r\n"))
	if err != nil || info.ToolkitVersion != "5.0.1" {
		t.Fatalf("padded line: %+v, %v", info, err)
	}
}

func TestCollectCANNWithToolkitAndNPUHeader(t *testing.T) {
	runner := newNPURunner().onFile(t, "npu-smi info", "npusmi/info.txt")
	b := &Baseline{}
	opts := &Options{
		Run:        runner,
		RootPrefix: filepath.Join("testdata", "cann", "toolkit"),
		Timeout:    2 * time.Second,
	}
	collectCANN(context.Background(), opts, b)

	cann := b.CANN
	if cann.ToolkitVersion != "8.0.RC3" {
		t.Errorf("ToolkitVersion = %q, want 8.0.RC3", cann.ToolkitVersion)
	}
	if cann.DriverVersion != "25.2.1" {
		t.Errorf("DriverVersion = %q, want 23.0.3", cann.DriverVersion)
	}
	if cann.FirmwareVersion != "7.7.0.9.220" {
		t.Errorf("FirmwareVersion = %q, want 7.5.0.1.0", cann.FirmwareVersion)
	}
	if cann.AscendHome != "/usr/local/Ascend/ascend-toolkit/latest" {
		t.Errorf("AscendHome = %q", cann.AscendHome)
	}
	if cann.VersionFile != "/usr/local/Ascend/ascend-toolkit/latest/version.cfg" {
		t.Errorf("VersionFile = %q", cann.VersionFile)
	}
	if cann.Source != "version.cfg+npu-smi" {
		t.Errorf("Source = %q, want version.cfg+npu-smi", cann.Source)
	}
	if got := npuUnavailableFor(b, "cann"); len(got) != 0 {
		t.Errorf("unexpected cann unavailability: %+v", got)
	}
}

func TestCollectCANNFromNestedVersionDir(t *testing.T) {
	runner := newNPURunner() // npu-smi absent: only the toolkit version is known
	b := &Baseline{}
	opts := &Options{
		Run:        runner,
		RootPrefix: filepath.Join("testdata", "cann", "nested"),
		Timeout:    2 * time.Second,
	}
	collectCANN(context.Background(), opts, b)

	cann := b.CANN
	if cann.ToolkitVersion != "8.0.0" {
		t.Errorf("ToolkitVersion = %q, want 8.0.0", cann.ToolkitVersion)
	}
	if cann.VersionFile != "/usr/local/Ascend/ascend-toolkit/latest/8.0.RC3/version.cfg" {
		t.Errorf("VersionFile = %q", cann.VersionFile)
	}
	if cann.AscendHome != "/usr/local/Ascend/ascend-toolkit/latest/8.0.RC3" {
		t.Errorf("AscendHome = %q", cann.AscendHome)
	}
	if cann.Source != "version.cfg" {
		t.Errorf("Source = %q, want version.cfg", cann.Source)
	}
	// The driver and firmware could not be measured: they must be reported as
	// unavailable with a field-level reason, never left silently empty.
	var fields []string
	for _, item := range npuUnavailableFor(b, "cann") {
		fields = append(fields, item.Field)
	}
	if len(fields) != 2 || fields[0] != "driver_version" || fields[1] != "firmware_version" {
		t.Errorf("unavailable fields = %v, want [driver_version firmware_version]", fields)
	}
}

func TestCollectCANNReusesProbedNPU(t *testing.T) {
	// collectNPU already parsed the npu-smi banner and copied the versions over;
	// collectCANN must not execute the tool a second time.
	runner := newNPURunner()
	b := &Baseline{}
	b.NPU.Tool = "npu-smi"
	b.NPU.Available = true
	b.NPU.ToolVersion = "25.2.1"
	b.CANN.DriverVersion = "25.2.1"
	b.CANN.FirmwareVersion = "7.7.0.9.220"

	opts := &Options{
		Run:        runner,
		RootPrefix: filepath.Join("testdata", "cann", "toolkit"),
		Timeout:    2 * time.Second,
	}
	collectCANN(context.Background(), opts, b)

	if len(runner.calls) != 0 {
		t.Errorf("npu-smi called again: %v", runner.calls)
	}
	if b.CANN.ToolkitVersion != "8.0.RC3" {
		t.Errorf("ToolkitVersion = %q", b.CANN.ToolkitVersion)
	}
	// Driver/firmware were pre-seeded by the NPU collector, so no npu-smi call
	// contributed here; only the toolkit file is a source for this pass.
	if b.CANN.Source != "version.cfg" {
		t.Errorf("Source = %q, want version.cfg", b.CANN.Source)
	}
}

func TestCollectCANNMissing(t *testing.T) {
	runner := newNPURunner() // npu-smi absent
	b := &Baseline{}
	opts := &Options{
		Run:        runner,
		RootPrefix: filepath.Join("testdata", "cann", "absent"),
		Timeout:    time.Second,
	}
	collectCANN(context.Background(), opts, b)

	if b.CANN.ToolkitVersion != "" || b.CANN.VersionFile != "" || b.CANN.AscendHome != "" {
		t.Errorf("CANN must stay empty, got %+v", b.CANN)
	}
	entries := npuUnavailableFor(b, "cann")
	if len(entries) != 1 {
		t.Fatalf("unavailability = %+v, want exactly one entry", entries)
	}
	if entries[0].Field != "" {
		t.Errorf("Field = %q, want empty (whole section)", entries[0].Field)
	}
	if !strings.Contains(entries[0].Reason, "version.cfg") {
		t.Errorf("Reason does not explain what was searched: %q", entries[0].Reason)
	}
}

func TestCollectCANNVersionFileWithoutVersionKey(t *testing.T) {
	runner := newNPURunner()
	b := &Baseline{}
	opts := &Options{
		Run:        runner,
		RootPrefix: filepath.Join("testdata", "cann", "garbage"),
		Timeout:    time.Second,
	}
	collectCANN(context.Background(), opts, b)

	if b.CANN.ToolkitVersion != "" {
		t.Errorf("ToolkitVersion = %q, want empty", b.CANN.ToolkitVersion)
	}
	// The file was found and read, so its path is still worth recording.
	if b.CANN.VersionFile != "/usr/local/Ascend/ascend-toolkit/latest/version.cfg" {
		t.Errorf("VersionFile = %q", b.CANN.VersionFile)
	}
	found := false
	for _, item := range npuUnavailableFor(b, "cann") {
		if item.Field == "toolkit_version" && item.Reason != "" {
			found = true
		}
	}
	if !found {
		t.Errorf("no toolkit_version unavailability entry: %+v", b.Unavailable)
	}
}

func TestCollectCANNGarbageNPUOutput(t *testing.T) {
	runner := newNPURunner().on("npu-smi info", readNPUFixture(t, "npusmi/garbage.txt"))
	b := &Baseline{}
	opts := &Options{
		Run:        runner,
		RootPrefix: filepath.Join("testdata", "cann", "toolkit"),
		Timeout:    time.Second,
	}
	collectCANN(context.Background(), opts, b)

	// The toolkit version is still measured; only the driver/firmware values
	// are missing, and they are reported rather than guessed.
	if b.CANN.ToolkitVersion != "8.0.RC3" {
		t.Errorf("ToolkitVersion = %q", b.CANN.ToolkitVersion)
	}
	if b.CANN.DriverVersion != "" || b.CANN.FirmwareVersion != "" {
		t.Errorf("invented versions: %+v", b.CANN)
	}
	if b.CANN.Source != "version.cfg" {
		t.Errorf("Source = %q", b.CANN.Source)
	}
	if len(npuUnavailableFor(b, "cann")) == 0 {
		t.Error("missing driver/firmware were not reported")
	}
}

func TestCannJoinRootAndDisplayPath(t *testing.T) {
	root := filepath.Join("testdata", "cann", "toolkit")
	joined := cannJoinRoot(root, "/usr/local/Ascend/ascend-toolkit/latest/version.cfg")
	if got := cannDisplayPath(root, joined); got != "/usr/local/Ascend/ascend-toolkit/latest/version.cfg" {
		t.Errorf("round trip = %q", got)
	}
	// A path outside the root is reported as-is instead of a bogus relative path.
	outside := filepath.Join("elsewhere", "version.cfg")
	if got := cannDisplayPath(root, outside); got != filepath.ToSlash(outside) {
		t.Errorf("outside path = %q", got)
	}
	if got := cannJoinRoot("", "/usr/local/Ascend"); !strings.HasSuffix(filepath.ToSlash(got), "usr/local/Ascend") {
		t.Errorf("cannJoinRoot with empty root = %q", got)
	}
}
