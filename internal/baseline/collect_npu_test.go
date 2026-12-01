package baseline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// npuRunner replays canned output per (name, args) key and records every call.
// The collector can only reach an external tool through Options.Run, so no test
// needs npu-smi to be installed (it never is on the Windows CI).
type npuRunner struct {
	outputs map[string]npuReply
	calls   []string
}

type npuReply struct {
	stdout []byte
	err    error
}

var errNpuSmiMissing = errors.New("exec: \"npu-smi\": executable file not found in $PATH")

func newNPURunner() *npuRunner {
	return &npuRunner{outputs: make(map[string]npuReply)}
}

// on registers a successful reply. key is the full command line, for example
// "npu-smi info -t board -i 0 -c 0".
func (r *npuRunner) on(key, stdout string) *npuRunner {
	r.outputs[key] = npuReply{stdout: []byte(stdout)}
	return r
}

// fail registers an execution failure (missing binary, non-zero exit, timeout).
func (r *npuRunner) fail(key string) *npuRunner {
	r.outputs[key] = npuReply{err: errNpuSmiMissing}
	return r
}

// onFile registers a reply read from testdata/<name>.
func (r *npuRunner) onFile(t *testing.T, key, name string) *npuRunner {
	t.Helper()
	return r.on(key, readNPUFixture(t, name))
}

func (r *npuRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	r.calls = append(r.calls, key)
	reply, ok := r.outputs[key]
	if !ok {
		return nil, errNpuSmiMissing
	}
	if reply.err != nil {
		return nil, reply.err
	}
	return reply.stdout, nil
}

// countPrefix counts recorded calls that start with prefix.
func (r *npuRunner) countPrefix(prefix string) int {
	count := 0
	for _, call := range r.calls {
		if strings.HasPrefix(call, prefix) {
			count++
		}
	}
	return count
}

// countExact counts recorded calls equal to key.
func (r *npuRunner) countExact(key string) int {
	count := 0
	for _, call := range r.calls {
		if call == key {
			count++
		}
	}
	return count
}

// readNPUFixture reads a fixture below testdata/.
func readNPUFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(data)
}

// npuUnavailableFor returns every recorded Unavailable entry for a section.
func npuUnavailableFor(b *Baseline, section string) []Unavailable {
	var out []Unavailable
	for _, item := range b.Unavailable {
		if item.Section == section {
			out = append(out, item)
		}
	}
	return out
}

// The real 910B2 bus ids used by the fixtures, in card order.
var npuFixtureBuses = []string{
	"0000:C1:00.0",
	"0000:01:00.0",
	"0000:02:00.0",
	"0000:03:00.0",
	"0000:04:00.0",
	"0000:05:00.0",
	"0000:06:00.0",
	"0000:07:00.0",
}

func TestParseNPUSmiInfoEightCards(t *testing.T) {
	rows, err := ParseNPUSmiInfo([]byte(readNPUFixture(t, "npusmi/info.txt")))
	if err != nil {
		t.Fatalf("ParseNPUSmiInfo: %v", err)
	}
	if len(rows) != 8 {
		t.Fatalf("parsed %d rows, want 8", len(rows))
	}
	for index := 0; index < 8; index++ {
		row, ok := rows[index]
		if !ok {
			t.Fatalf("card %d: row missing", index)
		}
		if row.Name != "910B2" {
			t.Errorf("card %d: Name = %q, want 910B2", index, row.Name)
		}
		if row.Health != "OK" {
			t.Errorf("card %d: Health = %q, want OK", index, row.Health)
		}
		if row.BusID != npuFixtureBuses[index] {
			t.Errorf("card %d: BusID = %q, want %q", index, row.BusID, npuFixtureBuses[index])
		}
		if row.HBMTotalMB != 65536 {
			t.Errorf("card %d: HBMTotalMB = %d, want 65536", index, row.HBMTotalMB)
		}
		if row.HBMUsedMB == 0 {
			t.Errorf("card %d: HBMUsedMB = 0, want a positive usage", index)
		}
	}
	// Exactly eight keys means the process table at the bottom of the fixture
	// did not leak in as a phantom card.
	if rows[0].Name != "910B2" || rows[7].Name != "910B2" {
		t.Errorf("process table leaked into rows: %+v", rows)
	}
}

func TestParseNPUSmiInfoMessy(t *testing.T) {
	// Extra padding and spaces around the HBM slash are tolerated.
	rows, err := ParseNPUSmiInfo([]byte(
		"|   0     910B2     |   OK   | 1.0  40   0  /  0    60896 / 65536 |\n" +
			"|  0   |   0000:C1:00.0   |  0   0 / 0   60896 / 65536 |\n"))
	if err != nil {
		t.Fatalf("padded table: %v", err)
	}
	row, ok := rows[0]
	if !ok {
		t.Fatalf("padded table: row missing: %+v", rows)
	}
	if row.Health != "OK" || row.BusID != "0000:C1:00.0" {
		t.Errorf("padded table: %+v", row)
	}
	if row.HBMUsedMB != 60896 || row.HBMTotalMB != 65536 {
		t.Errorf("padded table HBM = %d/%d, want 60896/65536", row.HBMUsedMB, row.HBMTotalMB)
	}

	// A missing Health column stays empty instead of borrowing the pad.
	rows, err = ParseNPUSmiInfo([]byte(
		"| 0  910B2 | | 1.0 40 0 / 0 |\n" +
			"| 0 | 0000:C1:00.0 | 0 0 / 0 60896 / 65536 |\n"))
	if err != nil {
		t.Fatalf("missing health: %v", err)
	}
	if got := rows[0].Health; got != "" {
		t.Errorf("missing health = %q, want empty", got)
	}
	if rows[0].BusID != "0000:C1:00.0" {
		t.Errorf("missing health still needs the bus id: %+v", rows[0])
	}

	// "NA" HBM must leave both counters at zero.
	rows, err = ParseNPUSmiInfo([]byte(
		"| 0  910B2 | OK | 1.0 40 |\n" +
			"| 0 | 0000:C1:00.0 | 0 0 / 0 NA |\n"))
	if err != nil {
		t.Fatalf("NA HBM: %v", err)
	}
	if rows[0].HBMUsedMB != 0 || rows[0].HBMTotalMB != 0 {
		t.Errorf("NA HBM invented values: %+v", rows[0])
	}

	// A chip row with no NPU row above it is dropped; the later NPU is parsed.
	rows, err = ParseNPUSmiInfo([]byte(
		"| 0 | 0000:C1:00.0 | 0 0 / 0 60896 / 65536 |\n" +
			"| 1  910B2 | OK | 1.0 40 |\n" +
			"| 0 | 0000:01:00.0 | 0 0 / 0 60892 / 65536 |\n"))
	if err != nil {
		t.Fatalf("orphan chip row: %v", err)
	}
	if _, ok := rows[0]; ok {
		t.Errorf("orphan chip row created card 0: %+v", rows)
	}
	if rows[1].BusID != "0000:01:00.0" || rows[1].HBMTotalMB != 65536 {
		t.Errorf("orphan chip row disturbed card 1: %+v", rows[1])
	}

	// A truncated table (NPU line only, no chip line) still yields the NPU and
	// leaves the chip-derived fields zero.
	rows, err = ParseNPUSmiInfo([]byte("| 2  910B2 | OK | 1.0 40 |\n"))
	if err != nil {
		t.Fatalf("truncated table: %v", err)
	}
	if rows[2].Name != "910B2" || rows[2].Health != "OK" {
		t.Errorf("truncated table lost the NPU row: %+v", rows[2])
	}
	if rows[2].BusID != "" || rows[2].HBMTotalMB != 0 || rows[2].HBMUsedMB != 0 {
		t.Errorf("truncated table invented chip values: %+v", rows[2])
	}

	// Nothing recognisable: an error, never a panic and never a phantom row.
	for _, input := range []string{"", "   \n\t\n", "npu-smi: error: NPU device not found", strings.Repeat("|", 300)} {
		if got, err := ParseNPUSmiInfo([]byte(input)); err == nil {
			t.Errorf("input %q: expected an error, got %+v", npuFirstLine(input), got)
		}
	}
}

func TestParseNPUSmiBoardEightCards(t *testing.T) {
	for index := 0; index < 8; index++ {
		data := readNPUFixture(t, fmt.Sprintf("npusmi/board-%d.txt", index))
		cards, err := ParseNPUSmiBoard([]byte(data))
		if err != nil {
			t.Fatalf("card %d: ParseNPUSmiBoard: %v", index, err)
		}
		if len(cards) != 1 {
			t.Fatalf("card %d: parsed %d cards, want 1", index, len(cards))
		}
		card := cards[0]
		if card.Index != index {
			t.Errorf("card %d: Index = %d", index, card.Index)
		}
		if card.Name != "910B2" {
			t.Errorf("card %d: Name = %q, want 910B2", index, card.Name)
		}
		// The real board block carries no Health, so the collector must source
		// it from the info table instead.
		if card.Health != "" {
			t.Errorf("card %d: Health = %q, want empty from board output", index, card.Health)
		}
		// "PCIe Bus Info" is the real spelling; it must populate BusID.
		if card.BusID != npuFixtureBuses[index] {
			t.Errorf("card %d: BusID = %q, want %q", index, card.BusID, npuFixtureBuses[index])
		}
		if wantBoard := fmt.Sprintf("0x%X", 0x31+index); card.BoardID != wantBoard {
			t.Errorf("card %d: BoardID = %q, want %q", index, card.BoardID, wantBoard)
		}
		if card.FirmwareVer != "7.7.0.9.220" {
			t.Errorf("card %d: FirmwareVer = %q", index, card.FirmwareVer)
		}
		// The board output has no HBM capacity; it must stay zero here and be
		// merged from the info table by collectNPU.
		if card.HBMTotalMB != 0 {
			t.Errorf("card %d: HBMTotalMB = %d, want 0 from board output", index, card.HBMTotalMB)
		}
	}
}

func TestParseNPUSmiBoardMalformed(t *testing.T) {
	inputs := []string{
		"",
		"   \n\t\n",
		"npu-smi: error: NPU device not found",
		"        ??? : ???\n        1234\n        : value-without-key",
		readNPUFixture(t, "npusmi/garbage.txt"),
		strings.Repeat("|", 200),
	}
	for _, input := range inputs {
		cards, err := ParseNPUSmiBoard([]byte(input))
		if err == nil {
			t.Errorf("input %q: expected an error, got %d cards", npuFirstLine(input), len(cards))
		}
		if len(cards) != 0 {
			t.Errorf("input %q: parsed %d cards, want 0", npuFirstLine(input), len(cards))
		}
	}

	// A block with a single identity field is still a card; unknown keys are
	// skipped rather than guessed.
	cards, err := ParseNPUSmiBoard([]byte("        Health : OK\n        Unknown Key : 42\n"))
	if err != nil {
		t.Fatalf("single-field block: %v", err)
	}
	if len(cards) != 1 || cards[0].Health != "OK" {
		t.Fatalf("single-field block: got %+v", cards)
	}
	if cards[0].HBMTotalMB != 0 || cards[0].BusID != "" {
		t.Errorf("single-field block invented values: %+v", cards[0])
	}
}

func TestParseNPUSmiBoardHBMUnits(t *testing.T) {
	cases := []struct {
		line string
		want uint64
	}{
		{"        HBM Capacity(MB)  : 65536", 65536},
		{"        HBM Capacity (MB) : 32768", 32768},
		{"        HBM Total(MB)     : 65536", 65536},
		{"        HBM Size(GB)      : 64", 65536},
		{"        HBM Capacity      : 32 GB", 32768},
		{"        HBM Capacity(MB)  : NA", 0},
	}
	for _, testCase := range cases {
		cards, err := ParseNPUSmiBoard([]byte(testCase.line + "\n        Health : OK\n"))
		if err != nil {
			t.Fatalf("%q: %v", testCase.line, err)
		}
		if cards[0].HBMTotalMB != testCase.want {
			t.Errorf("%q: HBMTotalMB = %d, want %d", testCase.line, cards[0].HBMTotalMB, testCase.want)
		}
	}
}

func TestParseNPUSmiHeader(t *testing.T) {
	header := ParseNPUSmiHeader([]byte(readNPUFixture(t, "npusmi/info.txt")))
	if header.ToolVersion != "25.2.1" {
		t.Errorf("ToolVersion = %q, want 25.2.1", header.ToolVersion)
	}
	if header.DriverVersion != "25.2.1" {
		t.Errorf("DriverVersion = %q, want 25.2.1", header.DriverVersion)
	}
	if header.FirmwareVersion != "7.7.0.9.220" {
		t.Errorf("FirmwareVersion = %q, want 7.5.0.1.0", header.FirmwareVersion)
	}

	// A banner without a driver/firmware line only yields the tool version; a
	// "Driver Version" line must never be mistaken for it.
	bannerOnly := "| npu-smi 24.1.rc1                 Version: 24.1.rc1 |"
	header = ParseNPUSmiHeader([]byte(bannerOnly))
	if header.ToolVersion != "24.1.rc1" || header.DriverVersion != "" || header.FirmwareVersion != "" {
		t.Errorf("banner-only header = %+v", header)
	}
	if got := ParseNPUSmiHeader([]byte("nothing to see here")); got != (NPUSmiHeader{}) {
		t.Errorf("garbage header = %+v, want empty", got)
	}
}

func TestParseNPUSmiTopoEightCards(t *testing.T) {
	topo, err := ParseNPUSmiTopo([]byte(readNPUFixture(t, "npusmi/topo.txt")))
	if err != nil {
		t.Fatalf("ParseNPUSmiTopo: %v", err)
	}
	if !topo.Available {
		t.Error("Available = false")
	}
	if topo.CardCount != 8 {
		t.Fatalf("CardCount = %d, want 8", topo.CardCount)
	}
	if len(topo.Peer) != 8 {
		t.Fatalf("len(Peer) = %d, want 8", len(topo.Peer))
	}
	for row := 0; row < 8; row++ {
		if len(topo.Peer[row]) != 8 {
			t.Fatalf("Peer[%d] width = %d, want 8 (CPU Affinity column must be dropped)", row, len(topo.Peer[row]))
		}
		if topo.Peer[row][row] != "X" {
			t.Errorf("Peer[%d][%d] = %q, want X", row, row, topo.Peer[row][row])
		}
	}
	if topo.Peer[0][1] != "HCCS" || topo.Peer[1][0] != "HCCS" {
		t.Errorf("symmetric links: Peer[0][1]=%q Peer[1][0]=%q", topo.Peer[0][1], topo.Peer[1][0])
	}
	if topo.Peer[6][7] != "SIO" || topo.Peer[7][6] != "HCCS" {
		t.Errorf("asymmetric link: Peer[6][7]=%q Peer[7][6]=%q", topo.Peer[6][7], topo.Peer[7][6])
	}
}

func TestParseNPUSmiTopoMalformed(t *testing.T) {
	for _, input := range []string{"", "   \n", "no labels here\n??? : ???", "NPU0 NPU1\n"} {
		topo, err := ParseNPUSmiTopo([]byte(input))
		if err == nil && topo != nil && topo.CardCount > 0 {
			t.Errorf("input %q: expected an error, got %+v", npuFirstLine(input), topo)
		}
		if err == nil {
			t.Errorf("input %q: expected a non-nil error", npuFirstLine(input))
		}
	}
	// A single-row table is legitimate (one card, no peers).
	topo, err := ParseNPUSmiTopo([]byte("NPU0 X\n"))
	if err != nil {
		t.Fatalf("single row: %v", err)
	}
	if topo.CardCount != 1 || len(topo.Peer) != 1 || topo.Peer[0][0] != "X" {
		t.Fatalf("single row: %+v", topo)
	}

	// Some builds print "NPU 0" with a space; the label must still be found.
	spaced, err := ParseNPUSmiTopo([]byte("NPU 0 X HCCS\nNPU 1 HCCS X\n"))
	if err != nil {
		t.Fatalf("spaced labels: %v", err)
	}
	if spaced.CardCount != 2 || spaced.Peer[0][1] != "HCCS" || spaced.Peer[1][0] != "HCCS" {
		t.Fatalf("spaced labels: %+v", spaced)
	}
}

func TestParseNPUSmiHCCSArrays(t *testing.T) {
	linkSpeed, laneMode := ParseNPUSmiHCCSArrays([]byte(readNPUFixture(t, "npusmi/hccs-0.txt")))
	if len(linkSpeed) != 8 {
		t.Fatalf("len(linkSpeed) = %d, want 8: %v", len(linkSpeed), linkSpeed)
	}
	for lane, value := range linkSpeed {
		if value != 25 {
			t.Errorf("linkSpeed[%d] = %d, want 25", lane, value)
		}
	}
	if len(laneMode) != 8 {
		t.Fatalf("len(laneMode) = %d, want 8: %v", len(laneMode), laneMode)
	}
	for lane, value := range laneMode {
		if value != 4 {
			t.Errorf("laneMode[%d] = %d, want 4", lane, value)
		}
	}
	if speed, mode := ParseNPUSmiHCCSArrays([]byte("garbage\n")); speed != nil || mode != nil {
		t.Errorf("garbage output = %v/%v, want nil", speed, mode)
	}
}

func TestCanonicalPCIAndNUMAMap(t *testing.T) {
	cases := map[string]string{
		"0000:81:00.0": "0000:81:00.0",
		"81:00.0":      "0000:81:00.0",
		"0:81:00.0":    "0000:81:00.0",
		"0000-81-00.0": "0000:81:00.0",
		"":             "",
		"NA":           "NA",
	}
	for input, want := range cases {
		if got := npuCanonicalPCI(input); got != want {
			t.Errorf("npuCanonicalPCI(%q) = %q, want %q", input, got, want)
		}
	}
	// Display form keeps the case npu-smi printed while padding the domain.
	display := map[string]string{
		"0000:C1:00.0": "0000:C1:00.0",
		"C1:00.0":      "0000:C1:00.0",
		"":             "",
		"NA":           "NA",
	}
	for input, want := range display {
		if got := npuDisplayPCI(input); got != want {
			t.Errorf("npuDisplayPCI(%q) = %q, want %q", input, got, want)
		}
	}

	nodes := npuLoadNUMAMap(filepath.Join("testdata", "npusmi", "sys"))
	if len(nodes) == 0 {
		t.Fatal("npuLoadNUMAMap found no fixture nodes")
	}
	if node, ok := nodes.lookup("0000:81:00.0"); !ok || node != 1 {
		t.Errorf("lookup(0000:81:00.0) = %d,%v want 1,true", node, ok)
	}
	if node, ok := nodes.lookup("0000:82:00.0"); !ok || node != 3 {
		t.Errorf("lookup(0000:82:00.0) = %d,%v want 3,true", node, ok)
	}
	// sysfs reports -1 for "no NUMA node"; that is unknown, not node -1.
	if node, ok := nodes.lookup("0000:87:00.0"); ok {
		t.Errorf("lookup(0000:87:00.0) = %d,true; -1 must be treated as unknown", node)
	}
	if _, ok := nodes.lookup("0000:99:00.0"); ok {
		t.Error("lookup(unknown bus) reported a node")
	}
	if got := npuLoadNUMAMap(filepath.Join("testdata", "does-not-exist")); got != nil {
		t.Errorf("missing sysfs = %v, want nil", got)
	}
}

func TestCollectNPUWithEightCards(t *testing.T) {
	runner := newNPURunner().onFile(t, "npu-smi info", "npusmi/info.txt")
	for index := 0; index < 8; index++ {
		runner.onFile(t, fmt.Sprintf("npu-smi info -t board -i %d -c 0", index),
			fmt.Sprintf("npusmi/board-%d.txt", index))
	}
	runner.onFile(t, "npu-smi info -t topo", "npusmi/topo.txt")

	b := &Baseline{}
	opts := &Options{
		Run:     runner,
		SysRoot: filepath.Join("testdata", "npusmi", "sys"),
		Timeout: 2 * time.Second,
	}
	collectNPU(context.Background(), opts, b)

	if !b.NPU.Available {
		t.Fatalf("Available = false, reason = %q", b.NPU.Reason)
	}
	if b.NPU.Tool != "npu-smi" {
		t.Errorf("Tool = %q", b.NPU.Tool)
	}
	if b.NPU.ToolVersion != "25.2.1" || b.NPU.DriverVersion != "25.2.1" {
		t.Errorf("versions = %q/%q", b.NPU.ToolVersion, b.NPU.DriverVersion)
	}
	if len(b.NPU.Cards) != 8 {
		t.Fatalf("len(Cards) = %d, want 8", len(b.NPU.Cards))
	}
	for index, card := range b.NPU.Cards {
		if card.Index != index {
			t.Errorf("card %d: Index = %d", index, card.Index)
		}
		if card.Health != "OK" {
			t.Errorf("card %d: Health = %q, want OK (merged from the info table)", index, card.Health)
		}
		if card.BusID != npuFixtureBuses[index] {
			t.Errorf("card %d: BusID = %q, want %q", index, card.BusID, npuFixtureBuses[index])
		}
		if card.HBMTotalMB != 65536 {
			t.Errorf("card %d: HBMTotalMB = %d, want 65536 (merged from the info table)", index, card.HBMTotalMB)
		}
		if card.FirmwareVer != "7.7.0.9.220" {
			t.Errorf("card %d: FirmwareVer = %q, want 7.7.0.9.220", index, card.FirmwareVer)
		}
		if card.BoardID != fmt.Sprintf("0x%X", 0x31+index) {
			t.Errorf("card %d: BoardID = %q, want %q", index, card.BoardID, fmt.Sprintf("0x%X", 0x31+index))
		}
	}
	// Explicit spot checks from the real-host shape.
	if b.NPU.Cards[0].BusID != "0000:C1:00.0" {
		t.Errorf("card 0 BusID = %q, want 0000:C1:00.0", b.NPU.Cards[0].BusID)
	}
	if b.NPU.Cards[0].BoardID != "0x31" {
		t.Errorf("card 0 BoardID = %q, want 0x31", b.NPU.Cards[0].BoardID)
	}
	// The fixture sysfs tree predates the real bus ids, so no NUMA node matches;
	// NUMA wiring itself is covered by TestCanonicalPCIAndNUMAMap.
	for index, card := range b.NPU.Cards {
		if card.NUMANode != nil && *card.NUMANode != 0 {
			t.Errorf("card %d: NUMANode = %v, want unknown", index, card.NUMANode)
		}
	}
	if b.NPU.Topology == nil {
		t.Fatal("Topology = nil")
	}
	if !b.NPU.Topology.Available || b.NPU.Topology.CardCount != 8 {
		t.Errorf("Topology = %+v", b.NPU.Topology)
	}
	// The banner versions are still forwarded to CANN.
	if b.CANN.DriverVersion != "25.2.1" || b.CANN.FirmwareVersion != "7.7.0.9.220" {
		t.Errorf("CANN versions = %q/%q", b.CANN.DriverVersion, b.CANN.FirmwareVersion)
	}
	if got := npuUnavailableFor(b, "npu"); len(got) != 0 {
		t.Errorf("unexpected npu unavailability: %+v", got)
	}

	// `npu-smi info` is fetched once for the banner and reused for the table.
	if got := runner.countExact("npu-smi info"); got != 1 {
		t.Errorf("`npu-smi info` ran %d times, want 1 (banner output must be reused)", got)
	}
	// Discovery must stop after three consecutive misses (indices 8, 9, 10).
	if got := runner.countPrefix("npu-smi info -t board"); got != 11 {
		t.Errorf("board probes = %d, want 11 (8 cards + 3 misses)", got)
	}
	if got := runner.countPrefix("npu-smi info -t board -i 11"); got != 0 {
		t.Errorf("probed index 11 after the miss limit: %d", got)
	}
}

func TestCollectNPUMissingTool(t *testing.T) {
	runner := newNPURunner() // every call fails like a missing binary
	b := &Baseline{}
	collectNPU(context.Background(), &Options{Run: runner}, b)

	if b.NPU.Available {
		t.Error("Available = true without npu-smi")
	}
	if b.NPU.Reason == "" {
		t.Fatal("Reason is empty")
	}
	if !strings.Contains(b.NPU.Reason, "npu-smi") {
		t.Errorf("Reason does not name the tool: %q", b.NPU.Reason)
	}
	if b.NPU.Tool != "" || b.NPU.ToolVersion != "" {
		t.Errorf("Tool/ToolVersion must stay empty, got %q/%q", b.NPU.Tool, b.NPU.ToolVersion)
	}
	if len(b.NPU.Cards) != 0 || b.NPU.Topology != nil {
		t.Errorf("Cards/Topology must stay empty: %+v", b.NPU)
	}
	if got := npuUnavailableFor(b, "npu"); len(got) != 1 || got[0].Reason == "" {
		t.Errorf("unavailability = %+v, want one npu entry with a reason", got)
	}
	// Only the presence probe may run: a missing tool is not probed 16 times.
	if len(runner.calls) != 1 {
		t.Errorf("calls = %v, want only the presence probe", runner.calls)
	}
}

func TestCollectNPUMalformedOutput(t *testing.T) {
	garbage := readNPUFixture(t, "npusmi/garbage.txt")
	runner := newNPURunner().on("npu-smi info", garbage)
	for index := 0; index < npuCardProbeLimit; index++ {
		runner.on(fmt.Sprintf("npu-smi info -t board -i %d -c 0", index), garbage)
	}
	runner.on("npu-smi info -t topo", garbage)

	b := &Baseline{}
	collectNPU(context.Background(), &Options{Run: runner}, b)

	if b.NPU.Available {
		t.Error("Available = true with unparsable board output")
	}
	if b.NPU.Reason == "" {
		t.Error("Reason is empty")
	}
	if len(b.NPU.Cards) != 0 {
		t.Errorf("Cards = %+v, want none", b.NPU.Cards)
	}
	if b.NPU.Topology != nil {
		t.Errorf("Topology = %+v, want nil", b.NPU.Topology)
	}
	if got := npuUnavailableFor(b, "npu"); len(got) == 0 {
		t.Error("no npu unavailability entry recorded")
	}
}

func TestCollectNPUHCCSFallback(t *testing.T) {
	runner := newNPURunner().onFile(t, "npu-smi info", "npusmi/info.txt")
	runner.onFile(t, "npu-smi info -t board -i 0 -c 0", "npusmi/board-0.txt")
	runner.onFile(t, "npu-smi info -t board -i 1 -c 0", "npusmi/board-1.txt")
	runner.fail("npu-smi info -t topo")
	runner.onFile(t, "npu-smi info -t hccs -i 0 -c 0", "npusmi/hccs-0.txt")
	runner.onFile(t, "npu-smi info -t hccs -i 1 -c 0", "npusmi/hccs-0.txt")

	b := &Baseline{}
	collectNPU(context.Background(), &Options{Run: runner}, b)

	if len(b.NPU.Cards) != 2 {
		t.Fatalf("len(Cards) = %d, want 2", len(b.NPU.Cards))
	}
	topo := b.NPU.Topology
	if topo == nil {
		t.Fatal("Topology = nil")
	}
	if !topo.Available {
		t.Fatalf("Topology.Available = false, reason %q", topo.Reason)
	}
	if topo.CardCount != 2 {
		t.Errorf("CardCount = %d, want 2", topo.CardCount)
	}
	if len(topo.Peer) != 0 {
		t.Errorf("Peer must stay empty without a matrix: %+v", topo.Peer)
	}
	if len(topo.LinkSpeed) != 2 || topo.LinkSpeed[0] != 25 || topo.LinkSpeed[1] != 25 {
		t.Errorf("LinkSpeed = %v, want [25 25]", topo.LinkSpeed)
	}
	if len(topo.LaneMode) != 2 || topo.LaneMode[0] != 4 || topo.LaneMode[1] != 4 {
		t.Errorf("LaneMode = %v, want [4 4]", topo.LaneMode)
	}
	if topo.Source != "npu-smi -t hccs" {
		t.Errorf("Source = %q", topo.Source)
	}
	if got := npuUnavailableFor(b, "npu"); len(got) != 0 {
		t.Errorf("unexpected npu unavailability: %+v", got)
	}
}

func TestCollectNPUTopologyUnavailable(t *testing.T) {
	runner := newNPURunner().onFile(t, "npu-smi info", "npusmi/info.txt")
	runner.onFile(t, "npu-smi info -t board -i 0 -c 0", "npusmi/board-0.txt")
	// topo and hccs both fail; board probes for 1..3 stop the scan.

	b := &Baseline{}
	collectNPU(context.Background(), &Options{Run: runner}, b)

	topo := b.NPU.Topology
	if topo == nil {
		t.Fatal("Topology = nil")
	}
	if topo.Available {
		t.Errorf("Topology.Available = true without any topology command")
	}
	if topo.Reason == "" {
		t.Error("Topology.Reason is empty")
	}
	found := false
	for _, item := range npuUnavailableFor(b, "npu") {
		if item.Field == "topology" && item.Reason != "" {
			found = true
		}
	}
	if !found {
		t.Errorf("no topology unavailability entry: %+v", b.Unavailable)
	}
}

func TestNpuSizeMB(t *testing.T) {
	cases := []struct {
		raw  string
		key  string
		want uint64
		ok   bool
	}{
		{"65536", "hbmcapacity", 65536, true},
		{"64 GB", "hbmcapacity", 65536, true},
		{"1024", "hbmcapacitykb", 1, true},
		{"NA", "hbmcapacity", 0, false},
		{"", "hbmcapacity", 0, false},
	}
	for _, testCase := range cases {
		got, ok := npuSizeMB(testCase.raw, testCase.key)
		if got != testCase.want || ok != testCase.ok {
			t.Errorf("npuSizeMB(%q,%q) = %d,%v want %d,%v",
				testCase.raw, testCase.key, got, ok, testCase.want, testCase.ok)
		}
	}
}

// npuFirstLine keeps failure messages readable for multi-line fixtures.
func npuFirstLine(value string) string {
	if index := strings.IndexByte(value, '\n'); index >= 0 {
		value = value[:index]
	}
	if len(value) > 40 {
		value = value[:40] + "..."
	}
	return value
}
