package baseline

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// renderFixture builds a fully populated eight-card baseline so the renderer is
// exercised against the kind of document a real Ascend host produces.
func renderFixture() *Baseline {
	b := &Baseline{
		Schema:      SchemaV1,
		GeneratedAt: "2026-01-02T03:04:05Z",
		ToolVersion: "test-1.0",
	}
	b.Host = HostInfo{
		Hostname:      "npu-node-01",
		OSName:        "openEuler",
		OSVersion:     "22.03 LTS",
		Kernel:        "5.10.0-60.18.0.50.oe2203.aarch64",
		Arch:          "aarch64",
		UptimeSeconds: 90061,
		BootTime:      "2026-01-01T00:00:00Z",
		Source:        "procfs",
	}
	b.CPU = CPUInfo{
		Model:      "Kunpeng 920",
		Vendor:     "HiSilicon",
		Sockets:    2,
		Cores:      64,
		Threads:    128,
		MaxFreqMHz: 2600,
		MinFreqMHz: 1000,
		CurFreqMHz: 2400,
		CacheKB:    map[string]int{"L1d": 64, "L2": 512, "L3": 65536},
		NUMA: []NUMANode{
			{ID: 0, CPUs: "0-31", MemTotalKB: 134217728, MemFreeKB: 67108864},
			{ID: 1, CPUs: "32-63", MemTotalKB: 134217728, MemFreeKB: 67108864},
		},
		Source: "procfs",
	}
	b.Memory = MemoryInfo{
		TotalKB:     268435456,
		FreeKB:      12345678,
		AvailableKB: 200000000,
		SwapTotalKB: 8388608,
		SwapFreeKB:  8388608,
		DIMMs: []DIMM{
			{Locator: "DIMM_A0", SizeMB: 32768, Type: "DDR4", SpeedMTs: 2933, Rank: "2Rx4", Serial: "****a1b2"},
		},
		Source: "procfs",
	}
	b.PCI = []PCIDevice{
		{Slot: "0000:00:00.0", VendorID: "19e5", DeviceID: "d802", Class: "Processing accelerators", Driver: "davinci", LinkSpeed: "16GT/s", LinkWidth: "16", IsNPU: true},
		{Slot: "0000:05:00.0", VendorID: "8086", DeviceID: "1592", Driver: "ixgbe", LinkSpeed: "8GT/s", LinkWidth: "8", IsNet: true},
		{Slot: "0000:06:00.0", VendorID: "144d", DeviceID: "a80a", Driver: "nvme", IsStorage: true},
	}
	b.Net = []NetIf{
		{Name: "eth0", MAC: "**:**:**:**:ee:ff", Driver: "ixgbe", SpeedMbps: 25000, Duplex: "Full", MTU: 9000, OperState: "up", NUMANode: NUMAOf(0), PCISlot: "0000:05:00.0", IsRDMA: true, RDMADevice: "mlx5_0", Source: "sysfs"},
		{Name: "lo", OperState: "unknown"},
	}
	b.Disk = []DiskDevice{
		{Name: "nvme0n1", Model: "SAMSUNG MZQL23T8HCLS", SizeGB: 3840.5, Mounts: []string{"/", "/var/lib/docker"}},
		{Name: "sda", Model: "ST8000NM", SizeGB: 8000, Rotational: true},
	}
	b.CANN = CANNInfo{
		ToolkitVersion:  "7.0.RC1",
		DriverVersion:   "23.0.rc1",
		FirmwareVersion: "7.0.0.1",
		AscendHome:      "/usr/local/Ascend",
		VersionFile:     "/usr/local/Ascend/ascend-toolkit/latest/version.cfg",
		Source:          "version.cfg",
	}
	b.Unavailable = []Unavailable{
		{Section: "memory", Field: "dimms", Reason: "dmidecode 需要 root 权限，容器内不可用"},
		{Section: "pci", Field: "link_speed", Reason: "lspci 未返回链路速率"},
	}
	b.Warnings = []string{"npudin 版本与驱动版本不一致，建议核对安装包"}

	// Eight cards, with a symmetric peer matrix. The 0/7 pair deliberately has
	// zero lanes so the SVG dashed-edge path is exercised.
	lanes := [8][8]int{
		{0, 4, 4, 4, 2, 2, 2, 0},
		{4, 0, 4, 4, 2, 2, 2, 2},
		{4, 4, 0, 4, 2, 2, 2, 2},
		{4, 4, 4, 0, 2, 2, 2, 2},
		{2, 2, 2, 2, 0, 4, 4, 4},
		{2, 2, 2, 2, 4, 0, 4, 4},
		{2, 2, 2, 2, 4, 4, 0, 4},
		{0, 2, 2, 2, 4, 4, 4, 0},
	}
	cards := make([]NPUCard, 8)
	peer := make([][]string, 8)
	for i := 0; i < 8; i++ {
		cards[i] = NPUCard{
			Index:       i,
			Name:        fmt.Sprintf("Atlas 800T A2-%d", i),
			Health:      "Healthy",
			BusID:       fmt.Sprintf("0000:%02x:00.0", i+1),
			BoardID:     fmt.Sprintf("board-%d", i),
			FirmwareVer: "7.0.0.1",
			HBMTotalMB:  65536,
			ChipCount:   1,
			NUMANode:    NUMAOf(i / 4),
		}
		peer[i] = make([]string, 8)
		for j := 0; j < 8; j++ {
			peer[i][j] = fmt.Sprintf("%d", lanes[i][j])
		}
	}
	b.NPU = NPUInfo{
		Available:     true,
		Tool:          "npu-smi",
		ToolVersion:   "23.0.rc1",
		DriverVersion: "23.0.rc1",
		Cards:         cards,
		Topology: &HCCSTopology{
			Available: true,
			CardCount: 8,
			Peer:      peer,
			LinkSpeed: []int{392, 392, 392, 392, 392, 392, 392, 392},
			LaneMode:  []int{4, 4, 4, 4, 2, 2, 2, 2},
			Source:    "npu-smi info -t topo",
		},
		Source: "npu-smi",
	}
	return b
}

// TestRenderHTMLTopology checks the centrepiece: the SVG diagram, all eight
// cards, the dashed zero-lane edge and the absence of any external asset.
func TestRenderHTMLTopology(t *testing.T) {
	b := renderFixture()
	out, err := RenderHTML(b)
	if err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	s := string(out)

	for _, want := range []string{
		"<!doctype html>",
		"<svg",
		"</svg>",
		"NPU-7",
		"stroke-dasharray", // the 0/7 pair has zero lanes
		"Atlas 800T A2-0",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("RenderHTML output missing %q", want)
		}
	}
	for _, card := range b.NPU.Cards {
		if !strings.Contains(s, card.Name) {
			t.Errorf("RenderHTML output missing card name %q", card.Name)
		}
	}
	// No JS, no external stylesheet, no CDN: the file must open offline.
	lower := strings.ToLower(s)
	for _, banned := range []string{"<script", "<link ", "src=\"http", "https://cdn", "echarts"} {
		if strings.Contains(lower, banned) {
			t.Errorf("RenderHTML output contains %q, want a standalone offline file", banned)
		}
	}
	if !strings.Contains(lower, "#050b14") || !strings.Contains(lower, "#4cc9f0") {
		t.Error("RenderHTML output is missing the project dark-theme palette")
	}
	// The fixture carries a masked MAC and a masked DIMM serial, so the header
	// must advertise redaction.
	if !strings.Contains(s, "badge-redacted") || !strings.Contains(s, ">redacted<") {
		t.Error("RenderHTML output is missing the redacted badge")
	}
}

// TestRenderTopologySVGIsWellFormed parses the generated SVG with encoding/xml:
// a browser handed malformed SVG draws nothing, so well-formedness is part of
// the contract, not a nicety.
func TestRenderTopologySVGIsWellFormed(t *testing.T) {
	for _, name := range []string{"eight cards", "four cards"} {
		b := renderFixture()
		if name == "four cards" {
			b.NPU.Cards = b.NPU.Cards[:4]
			b.NPU.Topology = nil
		}
		svg := renderTopologySVG(b)
		if svg == "" {
			t.Fatalf("%s: renderTopologySVG returned an empty document", name)
		}
		dec := xml.NewDecoder(strings.NewReader(svg))
		for {
			_, err := dec.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s: generated SVG is not well-formed XML: %v", name, err)
			}
		}
	}
}

// TestRenderHTMLEscapesCardName feeds a script tag through card Name and checks
// it can never reach the browser as markup.
func TestRenderHTMLEscapesCardName(t *testing.T) {
	b := renderFixture()
	b.NPU.Cards[0].Name = `<script>alert(1)</script>`

	out, err := RenderHTML(b)
	if err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	s := string(out)

	if strings.Contains(s, "<script") {
		t.Error("RenderHTML output contains a raw <script, want it escaped")
	}
	if strings.Contains(s, "<script>alert(1)</script>") {
		t.Error("RenderHTML output contains the unescaped card name")
	}
	if !strings.Contains(s, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("RenderHTML output is missing the escaped card name")
	}
}

// TestRenderMarkdownSections checks all required headings, the card names, the
// topology matrix and the unavailable reasons.
func TestRenderMarkdownSections(t *testing.T) {
	b := renderFixture()
	out, err := RenderMarkdown(b)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	s := string(out)

	for _, want := range []string{
		"# 机器基线",
		"## 1. 主机与系统",
		"## 2. CPU 与 NUMA",
		"## 3. 内存",
		"## 4. PCI 设备",
		"## 5. 网卡",
		"## 6. 磁盘",
		"## 7. NPU 与 HCCS 拓扑",
		"## 8. CANN 软件栈",
		"## 9. 不可用项",
		"## 怎么看",
		"NPU-7",
		"dmidecode 需要 root 权限，容器内不可用",
		"lspci 未返回链路速率",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("RenderMarkdown output missing %q", want)
		}
	}
	for _, card := range b.NPU.Cards {
		if !strings.Contains(s, card.Name) {
			t.Errorf("RenderMarkdown output missing card name %q", card.Name)
		}
	}
	// The peer matrix is indexed by card, so 8 data rows plus a header row.
	if strings.Count(s, "| NPU-") < 8 {
		t.Error("RenderMarkdown output is missing the HCCS peer matrix rows")
	}
}

// TestRenderHTMLNPUUnavailable verifies the "不可用" box replaces the diagram.
func TestRenderHTMLNPUUnavailable(t *testing.T) {
	b := &Baseline{Schema: SchemaV1, GeneratedAt: "2026-01-02T03:04:05Z"}
	b.NPU = NPUInfo{Available: false, Reason: "未找到 npu-smi 可执行文件"}

	out, err := RenderHTML(b)
	if err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	s := string(out)
	if strings.Contains(s, "<svg") {
		t.Error("RenderHTML emitted a topology SVG while NPU is unavailable")
	}
	if !strings.Contains(s, "未找到 npu-smi 可执行文件") {
		t.Error("RenderHTML is missing the NPU unavailable reason")
	}
	if !strings.Contains(s, "不可用") {
		t.Error("RenderHTML is missing the 不可用 marker")
	}
}

// TestRenderEmptyBaseline is the zero-value guard: no sections, no panic, no
// division by zero, and still a readable document.
func TestRenderEmptyBaseline(t *testing.T) {
	empty := &Baseline{}

	htmlOut, err := RenderHTML(empty)
	if err != nil {
		t.Fatalf("RenderHTML(&Baseline{}): %v", err)
	}
	if len(htmlOut) == 0 {
		t.Fatal("RenderHTML(&Baseline{}) returned an empty document")
	}
	if !strings.Contains(string(htmlOut), "</html>") {
		t.Error("RenderHTML(&Baseline{}) did not finish the document")
	}
	if !strings.Contains(string(htmlOut), "不可用") {
		t.Error("RenderHTML(&Baseline{}) is missing the unavailable notices")
	}

	mdOut, err := RenderMarkdown(empty)
	if err != nil {
		t.Fatalf("RenderMarkdown(&Baseline{}): %v", err)
	}
	for _, want := range []string{"# 机器基线", "## 9. 不可用项", "## 怎么看"} {
		if !strings.Contains(string(mdOut), want) {
			t.Errorf("RenderMarkdown(&Baseline{}) missing %q", want)
		}
	}

	// A nil document is the same contract: render something, never panic.
	if _, err := RenderHTML(nil); err != nil {
		t.Errorf("RenderHTML(nil): %v", err)
	}
	if _, err := RenderMarkdown(nil); err != nil {
		t.Errorf("RenderMarkdown(nil): %v", err)
	}
}

// TestRenderHTMLDeterministic guards against map iteration order leaking into
// the output: two renders of the same document must be byte identical.
func TestRenderHTMLDeterministic(t *testing.T) {
	b := renderFixture()
	first, err := RenderHTML(b)
	if err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	second, err := RenderHTML(b)
	if err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	if string(first) != string(second) {
		t.Error("RenderHTML output is not deterministic across calls")
	}

	mdFirst, err := RenderMarkdown(b)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	mdSecond, err := RenderMarkdown(b)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	if string(mdFirst) != string(mdSecond) {
		t.Error("RenderMarkdown output is not deterministic across calls")
	}
}

// TestRenderTopologySVGSmallCircle covers the circle layout used below eight
// cards, and confirms one ring per card.
func TestRenderTopologySVGSmallCircle(t *testing.T) {
	b := renderFixture()
	b.NPU.Cards = b.NPU.Cards[:4]
	b.NPU.Topology = &HCCSTopology{
		Available: true,
		CardCount: 4,
		Peer: [][]string{
			{"0", "4", "4", "4"},
			{"4", "0", "4", "4"},
			{"4", "4", "0", "4"},
			{"4", "4", "4", "0"},
		},
	}

	svg := renderTopologySVG(b)
	if !strings.HasPrefix(svg, "<svg") {
		t.Fatalf("renderTopologySVG did not start with <svg: %q", svg)
	}
	if !strings.Contains(svg, "NPU-3") {
		t.Error("renderTopologySVG is missing NPU-3")
	}
	if got := strings.Count(svg, "topo-chip-npu"); got != 4 {
		t.Errorf("renderTopologySVG drew %d NPU chips, want 4", got)
	}
	// Four cards form six undirected pairs, all with non-zero lanes.
	if got := strings.Count(svg, "<line "); got != 6 {
		t.Errorf("renderTopologySVG drew %d edges, want 6", got)
	}
}

// TestRenderJSON ensures the machine-readable output is still valid JSON with
// the schema field intact.
func TestRenderJSON(t *testing.T) {
	out, err := RenderJSON(renderFixture())
	if err != nil {
		t.Fatalf("RenderJSON: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("RenderJSON produced invalid JSON: %v", err)
	}
	if got := decoded["schema"]; got != SchemaV1 {
		t.Errorf("schema = %v, want %s", got, SchemaV1)
	}
	if !strings.Contains(string(out), "\n  \"schema\"") {
		t.Error("RenderJSON output is not indented")
	}
}

// TestRenderTopologyLinkTypeCells pins the real `npu-smi info -t topo` shape:
// each pair carries a link TYPE ("HCCS"/"SIO"/"NA"), not a lane count. A text
// cell must render as a solid edge; treating it as zero lanes would draw every
// real link dashed and tell the reader there is no connection.
func TestRenderTopologyLinkTypeCells(t *testing.T) {
	b := renderFixture()
	peer := make([][]string, 8)
	for i := range peer {
		peer[i] = make([]string, 8)
		for j := range peer[i] {
			switch {
			case i == j:
				peer[i][j] = "X"
			case j == 0 || i == 0:
				peer[i][j] = "SIO"
			case (i+j)%5 == 0:
				peer[i][j] = "NA"
			default:
				peer[i][j] = "HCCS"
			}
		}
	}
	b.NPU.Topology.Peer = peer

	html, err := RenderHTML(b)
	if err != nil {
		t.Fatalf("RenderHTML: %v", err)
	}
	out := string(html)

	// The real links must be present and shown as link types.
	for _, want := range []string{"HCCS", "SIO", "NA"} {
		if !strings.Contains(out, want) {
			t.Errorf("HTML missing link type %q in topology tooltips", want)
		}
	}
	if strings.Contains(out, "lane 值") {
		t.Error("tooltip still labels every cell as a lane count")
	}
	// Self cells ("X") must not become edges.
	if n := strings.Count(out, "<line "); n == 0 {
		t.Fatal("no topology edges rendered")
	}
	// NA pairs are the only dashed ones, so a fully connected "HCCS" matrix
	// must contain no dashed edge at all.
	allHCCS := make([][]string, 8)
	for i := range allHCCS {
		allHCCS[i] = make([]string, 8)
		for j := range allHCCS[i] {
			if i == j {
				allHCCS[i][j] = "X"
			} else {
				allHCCS[i][j] = "HCCS"
			}
		}
	}
	b.NPU.Topology.Peer = allHCCS
	html2, err := RenderHTML(b)
	if err != nil {
		t.Fatalf("RenderHTML(all HCCS): %v", err)
	}
	if strings.Contains(string(html2), "stroke-dasharray") {
		t.Error("solid HCCS links were rendered dashed")
	}

	// Markdown must not invent a unit for the undocumented link-speed array.
	md, err := RenderMarkdown(b)
	if err != nil {
		t.Fatalf("RenderMarkdown: %v", err)
	}
	if strings.Contains(string(md), "GB/s") {
		t.Error("markdown claims GB/s for an undocumented link-speed value")
	}
}
