package baseline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	// npuSmiTool is the only external tool this collector drives. It is
	// queried read-only: `info` and `info -t <type>` never change device state.
	npuSmiTool = "npu-smi"

	// npuCardProbeLimit bounds the card-index scan so a wedged driver cannot
	// make one baseline pass run forever.
	npuCardProbeLimit = 16
	// npuCardProbeMisses stops the scan after this many consecutive failures;
	// npu-smi reports "device not found" once the index passes the last card.
	npuCardProbeMisses = 3
	// npuTopoMaxCards bounds a garbage topology table (a real host tops out at
	// 64 dies).
	npuTopoMaxCards = 64
)

func collectNPU(ctx context.Context, opts *Options, b *Baseline) {
	npu := &b.NPU
	run := opts.Run
	if run == nil {
		run = NewExecRunner()
	}

	headerOut, err := npuSmiCall(ctx, opts, run, "info")
	if err != nil {
		npu.Available = false
		npu.Reason = "未能执行 npu-smi：" + err.Error() + "；若主机未安装 Ascend 驱动或没有 NPU 卡，这是预期结果"
		b.unavailable("npu", "", npu.Reason)
		return
	}
	npu.Tool = npuSmiTool
	npu.Source = npuSmiTool

	header := ParseNPUSmiHeader(headerOut)
	npu.ToolVersion = header.ToolVersion
	npu.DriverVersion = header.DriverVersion
	// NPUInfo has no firmware field, so the banner value belongs to the CANN
	// section. Copying it here lets collectCANN reuse it instead of parsing the
	// same banner a second time.
	if header.DriverVersion != "" || header.FirmwareVersion != "" {
		b.CANN.DriverVersion = npuFirstNonEmpty(b.CANN.DriverVersion, header.DriverVersion)
		b.CANN.FirmwareVersion = npuFirstNonEmpty(b.CANN.FirmwareVersion, header.FirmwareVersion)
		b.CANN.Source = npuSmiTool
	}

	cards := npuProbeCards(ctx, opts, run)
	if len(cards) == 0 {
		npu.Available = false
		npu.Reason = "npu-smi 可执行，但未解析到任何 NPU 板卡信息（可能没有 Ascend 设备，或该版本的 -t board 输出格式不支持）"
		b.unavailable("npu", "", npu.Reason)
		return
	}
	// The 910B2 board block has no Health field, no HBM capacity and spells the
	// bus id "PCIe Bus Info". The main `info` table (already fetched for the
	// banner above, so it is not executed again) is the only source for those,
	// so fold it in. A value the board output already provided is never
	// overwritten with an empty one from the table.
	if infoRows, err := ParseNPUSmiInfo(headerOut); err == nil {
		for i := range cards {
			row, ok := infoRows[cards[i].Index]
			if !ok {
				continue
			}
			if cards[i].Name == "" {
				cards[i].Name = row.Name
			}
			if cards[i].Health == "" {
				cards[i].Health = row.Health
			}
			if cards[i].BusID == "" {
				cards[i].BusID = row.BusID
			}
			if cards[i].HBMTotalMB == 0 {
				cards[i].HBMTotalMB = row.HBMTotalMB
			}
			if cards[i].HBMUsedMB == 0 {
				cards[i].HBMUsedMB = row.HBMUsedMB
			}
		}
	}
	// NUMA placement is best effort: only sysfs can answer it, and the answer
	// is keyed by the PCI bus id that npu-smi reported.
	if nodes := npuLoadNUMAMap(opts.SysRoot); len(nodes) > 0 {
		for i := range cards {
			if node, ok := nodes.lookup(cards[i].BusID); ok {
				cards[i].NUMANode = NUMAOf(node)
			}
		}
	}
	npu.Cards = cards
	npu.Available = true
	npu.Reason = ""

	topo := collectNPUTopology(ctx, opts, run, b, len(cards))
	npu.Topology = topo
	if topo != nil && !topo.Available && topo.Reason != "" {
		b.unavailable("npu", "topology", topo.Reason)
	}
}

// npuSmiCall runs one read-only npu-smi subcommand under Options.Timeout and
// rejects empty output: a successful exit with no bytes cannot be interpreted
// and must not be turned into zero-valued fields.
func npuSmiCall(ctx context.Context, opts *Options, run CommandRunner, args ...string) ([]byte, error) {
	callCtx := ctx
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	out, err := run.Run(callCtx, npuSmiTool, args...)
	command := npuSmiTool + " " + strings.Join(args, " ")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", command, err)
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil, fmt.Errorf("%s: 输出为空", command)
	}
	return out, nil
}

// npuProbeCards walks card indices 0..15 until three consecutive queries fail.
// The queried index is authoritative for NPUCard.Index because the board block
// does not always echo it.
func npuProbeCards(ctx context.Context, opts *Options, run CommandRunner) []NPUCard {
	cards := make([]NPUCard, 0, 8)
	seen := make(map[int]bool, 8)
	misses := 0
	for index := 0; index < npuCardProbeLimit && misses < npuCardProbeMisses; index++ {
		if ctx.Err() != nil {
			break
		}
		out, err := npuSmiCall(ctx, opts, run, "info", "-t", "board", "-i", strconv.Itoa(index), "-c", "0")
		if err != nil {
			misses++
			continue
		}
		parsed, err := ParseNPUSmiBoard(out)
		if err != nil || len(parsed) == 0 {
			misses++
			continue
		}
		misses = 0
		for _, card := range parsed {
			if len(parsed) == 1 {
				card.Index = index
			}
			if seen[card.Index] {
				continue
			}
			seen[card.Index] = true
			cards = append(cards, card)
		}
	}
	return cards
}

// collectNPUTopology prefers the card-to-card matrix and falls back to the
// per-card HCCS lane arrays when the matrix is unavailable.
func collectNPUTopology(ctx context.Context, opts *Options, run CommandRunner, b *Baseline, cardCount int) *HCCSTopology {
	if cardCount <= 0 {
		return nil
	}
	topoReason := ""
	if out, err := npuSmiCall(ctx, opts, run, "info", "-t", "topo"); err != nil {
		topoReason = fmt.Sprintf("-t topo 不可用：%v", err)
	} else if topo, err := ParseNPUSmiTopo(out); err != nil {
		topoReason = fmt.Sprintf("-t topo 解析失败：%v", err)
	} else if len(topo.Peer) > 0 {
		topo.Source = npuSmiTool + " -t topo"
		return topo
	} else {
		topoReason = "-t topo 输出中没有卡间拓扑矩阵"
	}
	return npuCollectHCCSFallback(ctx, opts, run, b, cardCount, topoReason)
}

// npuCollectHCCSFallback derives what it can from `-t hccs -i N -c 0`.
//
// The lane arrays are per card, not per peer, so they cannot rebuild the peer
// matrix: the result keeps Available=true only when at least one card answered,
// leaves Peer nil, and fills LinkSpeed/LaneMode only when every card reported a
// value (a partial slice would fabricate zeros for the missing cards).
//
// LinkSpeed and LaneMode are the raw integers npu-smi prints for the first lane
// of each card; npu-smi documents no unit for them, so they must not be
// relabelled as GB/s anywhere downstream.
func npuCollectHCCSFallback(ctx context.Context, opts *Options, run CommandRunner, b *Baseline, cardCount int, topoReason string) *HCCSTopology {
	speeds := make([]int, cardCount)
	modes := make([]int, cardCount)
	haveSpeed, haveMode := 0, 0
	for index := 0; index < cardCount; index++ {
		if ctx.Err() != nil {
			break
		}
		out, err := npuSmiCall(ctx, opts, run, "info", "-t", "hccs", "-i", strconv.Itoa(index), "-c", "0")
		if err != nil {
			continue
		}
		linkSpeed, laneMode := ParseNPUSmiHCCSArrays(out)
		if len(linkSpeed) > 0 {
			speeds[index] = linkSpeed[0]
			haveSpeed++
		}
		if len(laneMode) > 0 {
			modes[index] = laneMode[0]
			haveMode++
		}
	}
	if haveSpeed == 0 && haveMode == 0 {
		reason := "未能获取 HCCS 拓扑：" + topoReason
		return &HCCSTopology{Available: false, Reason: reason, CardCount: cardCount}
	}
	topo := &HCCSTopology{
		Available: true,
		CardCount: cardCount,
		Source:    npuSmiTool + " -t hccs",
	}
	if haveSpeed == cardCount {
		topo.LinkSpeed = speeds
	} else {
		b.unavailable("npu", "topology.link_speed",
			fmt.Sprintf("仅 %d/%d 张卡返回 HCCS 链路速率，已省略该字段", haveSpeed, cardCount))
	}
	if haveMode == cardCount {
		topo.LaneMode = modes
	} else {
		b.unavailable("npu", "topology.lane_mode",
			fmt.Sprintf("仅 %d/%d 张卡返回 HCCS Lane 模式，已省略该字段", haveMode, cardCount))
	}
	return topo
}

// ---------------------------------------------------------------------------
// Pure parsers. They take fixture bytes so they can be unit tested without any
// hardware, and they never panic on malformed input.
// ---------------------------------------------------------------------------

// NPUSmiHeader is the version banner printed by `npu-smi info`. Depending on
// the driver version the banner carries the tool version only (most common), or
// the tool version plus driver and firmware versions.
type NPUSmiHeader struct {
	ToolVersion     string
	DriverVersion   string
	FirmwareVersion string
}

var (
	npuBannerRE      = regexp.MustCompile(`(?i)\bnpu-smi\s+([A-Za-z0-9][A-Za-z0-9._\-]*)`)
	npuDriverColonRE = regexp.MustCompile(`(?i)\bdriver(?:\s+version)?\s*[:：]\s*([A-Za-z0-9][A-Za-z0-9._\-]*)`)
	npuDriverPlainRE = regexp.MustCompile(`(?i)\bdriver\s+version\s+([A-Za-z0-9][A-Za-z0-9._\-]*)`)
	npuFirmColonRE   = regexp.MustCompile(`(?i)\bfirmware(?:\s+version)?\s*[:：]\s*([A-Za-z0-9][A-Za-z0-9._\-]*)`)
	npuFirmPlainRE   = regexp.MustCompile(`(?i)\bfirmware\s+version\s+([A-Za-z0-9][A-Za-z0-9._\-]*)`)
	npuVersionKVRE   = regexp.MustCompile(`(?i)\bversion\s*[:：]\s*([A-Za-z0-9][A-Za-z0-9._\-]*)`)
)

// ParseNPUSmiHeader extracts the versions from the `npu-smi info` banner.
// Missing fields stay empty; a line that cannot be understood is skipped.
func ParseNPUSmiHeader(data []byte) NPUSmiHeader {
	var header NPUSmiHeader
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if header.DriverVersion == "" && strings.Contains(lower, "driver") {
			if match := npuDriverColonRE.FindStringSubmatch(line); match != nil {
				header.DriverVersion = match[1]
			} else if match := npuDriverPlainRE.FindStringSubmatch(line); match != nil {
				header.DriverVersion = match[1]
			}
		}
		if header.FirmwareVersion == "" && strings.Contains(lower, "firmware") {
			if match := npuFirmColonRE.FindStringSubmatch(line); match != nil {
				header.FirmwareVersion = match[1]
			} else if match := npuFirmPlainRE.FindStringSubmatch(line); match != nil {
				header.FirmwareVersion = match[1]
			}
		}
		if header.ToolVersion == "" {
			if match := npuBannerRE.FindStringSubmatch(line); match != nil {
				header.ToolVersion = match[1]
			}
		}
	}
	// Fallback: builds that print "Version: x" without the tool name. This runs
	// only after the banner scan so a "Driver Version" line cannot be mistaken
	// for the tool version.
	if header.ToolVersion == "" {
		for _, raw := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(raw)
			lower := strings.ToLower(line)
			if line == "" || strings.Contains(lower, "driver") || strings.Contains(lower, "firmware") {
				continue
			}
			if match := npuVersionKVRE.FindStringSubmatch(line); match != nil {
				header.ToolVersion = match[1]
				break
			}
		}
	}
	return header
}

// NPUInfoRow is one NPU's data from the `npu-smi info` main table. The 910B2
// build prints each card on two lines: an NPU line carrying the index, name and
// Health, then a chip line carrying the chip index, PCI bus id and the live
// HBM-Usage "used/total". Only the fields that can be attributed to a card are
// kept; an unparsable value stays at its zero value rather than being guessed.
type NPUInfoRow struct {
	Health     string
	BusID      string
	HBMUsedMB  uint64
	HBMTotalMB uint64
	Name       string
}

// ParseNPUSmiInfo parses the main `npu-smi info` table into one row per NPU.
//
// The table is pipe delimited and prints each card on two consecutive lines:
//
//	| 0   910B2          | OK            | ...   HBM-Usage(MB) |
//	| 0                  | 0000:C1:00.0  | ...   60896/ 65536   |
//
// The first line's leading cell holds the NPU index and name; the second line's
// leading cell is the chip index and its second cell is the PCI address. The
// chip line is attached to the most recently seen NPU line (the chip index
// restarts at 0 for every NPU, so it is not a stable key). Header, separator and
// process rows, and any line this parser does not understand, are ignored: a
// truncated table therefore yields the rows it could read without inventing
// numbers and without panicking.
func ParseNPUSmiInfo(data []byte) (map[int]NPUInfoRow, error) {
	rows := make(map[int]NPUInfoRow, 8)
	lastNPU := -1
	for _, raw := range strings.Split(string(data), "\n") {
		cells := npuPipeCells(raw)
		if len(cells) == 0 {
			continue
		}
		lead := strings.Fields(cells[0])
		if len(lead) == 0 {
			continue
		}
		index, ok := npuAtoi(lead[0])
		if !ok || index < 0 {
			continue
		}
		if len(lead) >= 2 {
			// NPU line: the leading cell is "0   910B2". A real chip name
			// carries a letter, which also keeps the process table's
			// "NPU Chip" rows ("0   0   <pid> ...") out.
			name := lead[1]
			if !npuHasASCIILetter(name) {
				continue
			}
			row := rows[index]
			row.Name = name
			if len(cells) >= 2 {
				if health := cells[1]; health != "" {
					row.Health = health
				}
			}
			rows[index] = row
			lastNPU = index
			continue
		}
		// The leading cell is only the index: either a chip line, or an NPU
		// line whose name was printed in its own cell.
		if len(cells) < 2 {
			continue
		}
		second := cells[1]
		if npuLooksLikePCI(second) {
			if lastNPU < 0 {
				continue // chip line with no NPU line above it
			}
			row := rows[lastNPU]
			row.BusID = npuDisplayPCI(second)
			if used, total := npuHBMUsage(cells); total != 0 {
				row.HBMUsedMB = used
				row.HBMTotalMB = total
			}
			rows[lastNPU] = row
			continue
		}
		if second == "" || !npuHasASCIILetter(second) {
			continue
		}
		row := rows[index]
		row.Name = second
		if len(cells) >= 3 {
			if health := cells[2]; health != "" {
				row.Health = health
			}
		}
		rows[index] = row
		lastNPU = index
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("npu-smi info: no NPU row found")
	}
	return rows, nil
}

// ParseNPUSmiBoard parses `npu-smi info -t board -i N -c 0`. The command prints
// a flat "Key : Value" block; several blocks may be concatenated, in which case
// one NPUCard is returned per block. A block without any identity field
// (name/health/board id/bus id) is dropped rather than guessed.
func ParseNPUSmiBoard(data []byte) ([]NPUCard, error) {
	cards := make([]NPUCard, 0, 1)
	current := make(map[string]string, 24)
	flush := func() {
		if len(current) == 0 {
			return
		}
		if card, ok := npuCardFromKV(current); ok {
			cards = append(cards, card)
		}
		current = make(map[string]string, 24)
	}
	for _, raw := range strings.Split(string(data), "\n") {
		key, value, ok := npuSplitKV(npuCleanLine(raw))
		if !ok {
			continue
		}
		normalized := npuNormalizeKey(key)
		if normalized == "" {
			continue
		}
		// "NPU ID" opens a new block; "Chip ID" stays inside the current one.
		if normalized == "npuid" || normalized == "npid" {
			flush()
		}
		current[normalized] = value
	}
	flush()
	if len(cards) == 0 {
		return nil, fmt.Errorf("npu-smi board: no board field found")
	}
	return cards, nil
}

// npuCardFromKV turns one normalized block into a card.
func npuCardFromKV(values map[string]string) (NPUCard, bool) {
	var card NPUCard
	if raw, ok := npuValue(values, "npuid", "npid"); ok {
		if index, ok := npuFirstInt(raw); ok && index >= 0 {
			card.Index = index
		}
	}
	card.Name = npuValueText(values, "chipname", "npuname", "productname")
	card.Health = npuValueText(values, "health", "healthstatus")
	card.BoardID = npuValueText(values, "boardid")
	card.FirmwareVer = npuValueText(values, "npufirmwareversion", "firmwareversion", "fwversion")
	// The 910B2 board block spells the PCI bus as "PCIe Bus Info"
	// (normalised to "pciebusinfo"); the older aliases are kept for other
	// builds. Store it as printed so the document shows "0000:C1:00.0", and
	// let NUMA lookups canonicalise it internally.
	if raw, ok := npuValue(values, "busid", "pcibusid", "pciebusid", "pciebusinfo", "bdf"); ok {
		card.BusID = npuDisplayPCI(raw)
	}
	if mb, ok := npuHBMTotalMB(values); ok {
		card.HBMTotalMB = mb
	}
	// Without an identity field the block is not a card (for example the
	// process table some builds print after the board block).
	if card.Name == "" && card.Health == "" && card.BoardID == "" && card.BusID == "" {
		return NPUCard{}, false
	}
	return card, true
}

// npuHBMTotalMB reads the HBM size, whichever alias this npu-smi build uses.
func npuHBMTotalMB(values map[string]string) (uint64, bool) {
	for _, alias := range []string{
		"hbmcapacity", "hbmtotal", "hbmsize",
		"hbmcapacitymb", "hbmtotalmb", "hbmsizemb",
		"hbmcapacitygb", "hbmtotalgb", "hbmsizegb",
	} {
		raw, ok := values[alias]
		if !ok {
			continue
		}
		if mb, ok := npuSizeMB(raw, alias); ok {
			return mb, true
		}
	}
	return 0, false
}

// npuSizeMB converts a size value plus its (optional) unit into MB.
func npuSizeMB(raw, key string) (uint64, bool) {
	value, ok := npuFirstInt(raw)
	if !ok || value < 0 {
		return 0, false
	}
	unit := strings.ToLower(key + " " + raw)
	switch {
	case strings.Contains(unit, "gb") || strings.Contains(unit, "gib"):
		return uint64(value) * 1024, true
	case strings.Contains(unit, "kb"):
		return uint64(value) / 1024, true
	default:
		return uint64(value), true
	}
}

// ParseNPUSmiTopo parses the card-to-card matrix printed by `npu-smi info -t
// topo`. The header row names the peer columns ("NPU0 NPU1 ... CPU Affinity")
// and each row starts with the source card label. Cell text is kept verbatim
// ("HCCS", "SIO", "NA", "X" for self) because its vocabulary is driver
// dependent and mapping it to anything else would invent semantics.
func ParseNPUSmiTopo(data []byte) (*HCCSTopology, error) {
	type topoRow struct {
		index int
		cells []string
	}
	rows := make([]topoRow, 0, 8)
	var columns []int
	maxIndex := -1
	for _, raw := range strings.Split(string(data), "\n") {
		fields := npuTopoFields(raw)
		if len(fields) < 2 {
			continue
		}
		if header, ok := npuTopoHeader(fields); ok {
			if columns == nil {
				columns = header
			}
			continue
		}
		index, ok := npuTopoLabel(fields[0])
		if !ok {
			continue
		}
		cells := make([]string, 0, len(fields)-1)
		for _, field := range fields[1:] {
			cells = append(cells, strings.TrimSpace(field))
		}
		rows = append(rows, topoRow{index: index, cells: cells})
		if index > maxIndex {
			maxIndex = index
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("npu-smi topo: no NPU row found")
	}
	cardCount := maxIndex + 1
	for _, column := range columns {
		if column+1 > cardCount {
			cardCount = column + 1
		}
	}
	if cardCount <= 0 || cardCount > npuTopoMaxCards {
		return nil, fmt.Errorf("npu-smi topo: implausible card count %d", cardCount)
	}
	peer := make([][]string, cardCount)
	for i := range peer {
		peer[i] = make([]string, cardCount)
	}
	// A row may be printed twice (for example mirroring information); the first
	// occurrence wins so a later partial row cannot blank a known cell.
	filled := make([]bool, cardCount)
	for _, row := range rows {
		if row.index < 0 || row.index >= cardCount || filled[row.index] {
			continue
		}
		filled[row.index] = true
		for position, cell := range row.cells {
			target := position
			if len(columns) > 0 {
				if position >= len(columns) {
					break // trailing CPU Affinity column
				}
				target = columns[position]
			}
			if target < 0 || target >= cardCount {
				continue
			}
			peer[row.index][target] = cell
		}
	}
	return &HCCSTopology{
		Available: true,
		CardCount: cardCount,
		Peer:      peer,
		Source:    npuSmiTool + " -t topo",
	}, nil
}

// npuTopoHeader reports whether fields is a column header and returns the card
// index of each column. Only trailing text ("CPU Affinity") may follow the last
// NPU column.
func npuTopoHeader(fields []string) ([]int, bool) {
	columns := make([]int, 0, len(fields))
	last := -1
	for i, field := range fields {
		if index, ok := npuTopoLabel(field); ok {
			columns = append(columns, index)
			last = i
		}
	}
	if len(columns) < 2 || last < 0 {
		return nil, false
	}
	for i := 0; i <= last; i++ {
		if _, ok := npuTopoLabel(fields[i]); !ok {
			return nil, false
		}
	}
	return columns, true
}

var npuLabelRE = regexp.MustCompile(`(?i)^NPU[-_ ]?(\d+)$`)

// npuTopoLabel parses one "NPU7" / "NPU-7" label.
func npuTopoLabel(field string) (int, bool) {
	match := npuLabelRE.FindStringSubmatch(strings.TrimSpace(field))
	if match == nil {
		return 0, false
	}
	index, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	return index, true
}

// npuNormalizeTopoLine removes the box drawing a bordered table may use.
func npuNormalizeTopoLine(raw string) string {
	return strings.NewReplacer("|", " ", "\t", " ").Replace(raw)
}

// npuTopoFields splits one topology line and rejoins a spaced "NPU 0" label, so
// a build that separates the prefix from the index is still understood.
func npuTopoFields(raw string) []string {
	fields := strings.Fields(npuNormalizeTopoLine(raw))
	if len(fields) < 2 {
		return fields
	}
	merged := make([]string, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		if strings.EqualFold(fields[i], "npu") && i+1 < len(fields) && npuAllDigits(fields[i+1]) {
			merged = append(merged, "NPU"+fields[i+1])
			i++
			continue
		}
		merged = append(merged, fields[i])
	}
	return merged
}

func npuAllDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

// ParseNPUSmiHCCSArrays parses the per-card lane arrays of `npu-smi info -t
// hccs -i N -c 0`. Only link speed and lane mode are returned: the remaining
// arrays (packets, bytes, retries) are counters, not inventory.
func ParseNPUSmiHCCSArrays(data []byte) (linkSpeed, laneMode []int) {
	for _, raw := range strings.Split(string(data), "\n") {
		line := npuCleanLine(raw)
		if line == "" || !strings.HasPrefix(strings.ToLower(line), "hccs") {
			continue
		}
		match := npuHCCSLineRE.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		key := npuNormalizeKey(match[1])
		values := npuInts(match[2])
		if key == "" || len(values) == 0 {
			continue
		}
		switch {
		case strings.Contains(key, "linkspeed"), strings.Contains(key, "lanespeed"):
			if linkSpeed == nil {
				linkSpeed = values
			}
		case strings.Contains(key, "lanemode"), strings.Contains(key, "linkmode"), strings.Contains(key, "linemode"):
			if laneMode == nil {
				laneMode = values
			}
		}
	}
	return linkSpeed, laneMode
}

var (
	npuHCCSLineRE = regexp.MustCompile(`(?i)^(?:hccs\s+)?([a-z][a-z0-9 _\-]*?)\s*[:：]\s*(.*)$`)
	npuIntRE      = regexp.MustCompile(`-?\d+`)
)

// ---------------------------------------------------------------------------
// Shared little helpers (all collectors in this package are ASCII/defensive).
// ---------------------------------------------------------------------------

// npuCleanLine strips the leading/trailing table border from one output line.
func npuCleanLine(raw string) string {
	line := strings.TrimSpace(raw)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	return strings.TrimSpace(line)
}

// npuPipeCells splits one pipe-delimited table line into trimmed cells, dropping
// the empty cells produced by the leading and trailing borders. A line without
// any '|' (a separator or free-form text) yields nil.
func npuPipeCells(raw string) []string {
	line := strings.TrimSpace(raw)
	if !strings.Contains(line, "|") {
		return nil
	}
	parts := strings.Split(line, "|")
	if len(parts) > 0 && strings.TrimSpace(parts[0]) == "" {
		parts = parts[1:]
	}
	if len(parts) > 0 && strings.TrimSpace(parts[len(parts)-1]) == "" {
		parts = parts[:len(parts)-1]
	}
	cells := make([]string, len(parts))
	for i, part := range parts {
		cells[i] = strings.TrimSpace(part)
	}
	return cells
}

// npuAtoi parses a bare non-negative integer cell; anything else is rejected so
// header labels like "NPU" or "Chip" never become an index.
func npuAtoi(value string) (int, bool) {
	if !npuAllDigits(value) {
		return 0, false
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// npuLooksLikePCI reports whether value is a PCI address, tolerating the '-'
// separator a Windows fixture tree must use instead of ':'.
func npuLooksLikePCI(value string) bool {
	return npuPCIAddressRE.MatchString(strings.ReplaceAll(strings.TrimSpace(value), "-", ":"))
}

// npuHBMUsage extracts the HBM used/total pair from a chip line. Builds that
// print HBM-Usage in its own column are read from that cell; the 910B2 build
// merges AICore, Memory-Usage and HBM-Usage into one cell ("0   0 / 0   60896/
// 65536"), where HBM is the last pair. A cell holding "NA", "-" or anything
// unparsable yields 0, 0 rather than a guessed number.
func npuHBMUsage(cells []string) (uint64, uint64) {
	if len(cells) >= 5 {
		if match := npuRatioRE.FindStringSubmatch(cells[4]); match != nil {
			return npuRatioPair(match)
		}
		return 0, 0
	}
	if len(cells) < 3 {
		return 0, 0
	}
	matches := npuRatioRE.FindAllStringSubmatch(strings.Join(cells[2:], " "), -1)
	if len(matches) == 0 {
		return 0, 0
	}
	return npuRatioPair(matches[len(matches)-1])
}

// npuRatioPair converts a regex match into (used, total).
func npuRatioPair(match []string) (uint64, uint64) {
	used, errUsed := strconv.ParseUint(match[1], 10, 64)
	total, errTotal := strconv.ParseUint(match[2], 10, 64)
	if errUsed != nil || errTotal != nil {
		return 0, 0
	}
	return used, total
}

// npuSplitKV splits "Key : Value". The first ':' wins, so a PCI bus id inside
// the value ("0000:81:00.0") is preserved. A key must contain an ASCII letter:
// this rejects box drawing and bare numbers without special-casing them.
func npuSplitKV(line string) (key, value string, ok bool) {
	index := strings.IndexAny(line, ":：")
	if index <= 0 {
		return "", "", false
	}
	key = strings.TrimSpace(line[:index])
	// '：' is a 3-byte rune, ':' is one byte.
	offset := 1
	if line[index] != ':' {
		offset = len("：")
	}
	value = strings.TrimSpace(strings.TrimSuffix(line[index+offset:], "|"))
	if key == "" || len(key) > 48 || !npuHasASCIILetter(key) {
		return "", "", false
	}
	return key, value, true
}

func npuHasASCIILetter(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return false
}

// npuNormalizeKey lowercases a key and removes everything that is not a letter
// or digit, so "HBM Capacity(MB)" becomes "hbmcapacitymb" and "HBM Capacity"
// becomes "hbmcapacity". Keeping the unit letters is deliberate: it lets the
// HBM parser tell MB from GB. The same normaliser handles version.cfg keys,
// which merely lose their dashes and spaces.
func npuNormalizeKey(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// npuValue returns the first non-empty value among aliases.
func npuValue(values map[string]string, aliases ...string) (string, bool) {
	for _, alias := range aliases {
		value := strings.TrimSpace(values[alias])
		if value != "" {
			return value, true
		}
	}
	return "", false
}

// npuValueText is npuValue for fields where the empty string is not a value.
func npuValueText(values map[string]string, aliases ...string) string {
	value, _ := npuValue(values, aliases...)
	return value
}

// npuFirstInt returns the first integer in value.
func npuFirstInt(value string) (int, bool) {
	match := npuIntRE.FindString(value)
	if match == "" {
		return 0, false
	}
	parsed, err := strconv.Atoi(match)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// npuInts returns every integer in value; a non-numeric value yields nil.
func npuInts(value string) []int {
	matches := npuIntRE.FindAllString(value, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]int, 0, len(matches))
	for _, match := range matches {
		parsed, err := strconv.Atoi(match)
		if err != nil {
			continue
		}
		out = append(out, parsed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var (
	npuPCIAddressRE = regexp.MustCompile(`(?i)^(?:[0-9a-f]{1,4}:)?[0-9a-f]{1,2}:[0-9a-f]{1,2}\.[0-7]$`)
	// npuRatioRE matches the "used / total" HBM pair, tolerating the spaces the
	// real output puts around the slash ("60896/ 65536").
	npuRatioRE = regexp.MustCompile(`(\d+)\s*/\s*(\d+)`)
)

// npuDisplayPCI normalises a PCI address to the "dddd:bb:dd.f" shape npu-smi and
// sysfs both print, but preserves the letter case exactly as it was reported
// (real 910B2 bus ids use an uppercase function, e.g. "0000:C1:00.0"). NUMA
// matching still goes through npuCanonicalPCI, which lowercases.
func npuDisplayPCI(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	candidate := strings.ReplaceAll(value, "-", ":")
	if !npuPCIAddressRE.MatchString(candidate) {
		return value
	}
	parts := strings.Split(candidate, ":")
	if len(parts) == 2 {
		parts = append([]string{"0000"}, parts...)
	}
	if len(parts[0]) < 4 {
		parts[0] = strings.Repeat("0", 4-len(parts[0])) + parts[0]
	}
	return strings.Join(parts, ":")
}

// npuCanonicalPCI normalises a PCI address to "dddd:bb:dd.f" so an npu-smi
// "81:00.0" and a sysfs "0000:81:00.0" refer to the same device. Values that do
// not look like a PCI address are returned untouched.
//
// '-' is accepted as a separator because a Windows fixture tree cannot contain
// ':' in a directory name; live sysfs always uses ':'.
func npuCanonicalPCI(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return ""
	}
	candidate := strings.ReplaceAll(value, "-", ":")
	if !npuPCIAddressRE.MatchString(candidate) {
		return strings.TrimSpace(raw)
	}
	parts := strings.Split(candidate, ":")
	if len(parts) == 2 {
		parts = append([]string{"0000"}, parts...)
	}
	if len(parts[0]) < 4 {
		parts[0] = strings.Repeat("0", 4-len(parts[0])) + parts[0]
	}
	return strings.Join(parts, ":")
}

// npuNUMAMap maps a canonical PCI address to its sysfs NUMA node.
type npuNUMAMap map[string]int

// lookup reports the NUMA node for a bus id. A node of -1 in sysfs means "not
// known", and is reported as absent so callers keep the field empty.
func (m npuNUMAMap) lookup(busID string) (int, bool) {
	key := npuCanonicalPCI(busID)
	if key == "" {
		return 0, false
	}
	node, ok := m[key]
	if !ok || node < 0 {
		return 0, false
	}
	return node, true
}

// npuLoadNUMAMap indexes {SysRoot}/bus/pci/devices/*/numa_node. A sysfs tree
// without the directory yields nil, which callers treat as "no NUMA data".
func npuLoadNUMAMap(sysRoot string) npuNUMAMap {
	if strings.TrimSpace(sysRoot) == "" {
		return nil
	}
	dir := filepath.Join(sysRoot, "bus", "pci", "devices")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	nodes := make(npuNUMAMap, len(entries))
	for _, entry := range entries {
		// /sys/bus/pci/devices/<slot> is a SYMLINK to ../../../devices/..., so
		// IsDir() is false there. Skipping non-directories silently emptied this
		// map on every real host while fixture trees (real dirs) passed.
		key := npuCanonicalPCI(entry.Name())
		if key == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name(), "numa_node"))
		if err != nil {
			continue
		}
		node, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || node < 0 {
			continue
		}
		nodes[key] = node
	}
	return nodes
}

// npuFirstNonEmpty returns the first value that is not blank.
func npuFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
