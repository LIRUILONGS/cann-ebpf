package baseline

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"sort"
	"strconv"
	"strings"
)

// renderNA marks a field that was not collected. It is deliberately never "0":
// a missing measurement and a measured zero are different facts, and the whole
// point of this document is that a reader can tell them apart.
const renderNA = "—"

// renderRedactedPrefix is what redact.go puts in front of a masked identifier.
const renderRedactedPrefix = "****"

// RenderJSON returns the indented JSON document.
func RenderJSON(b *Baseline) ([]byte, error) {
	if b == nil {
		return []byte("null"), nil
	}
	return json.MarshalIndent(b, "", "  ")
}

// ---------------------------------------------------------------------------
// Markdown
// ---------------------------------------------------------------------------

// RenderMarkdown returns the human-readable Chinese summary. Every section is
// emitted even when it is empty, because a missing section and a section that
// says "unavailable" mean different things to an operator.
func RenderMarkdown(b *Baseline) ([]byte, error) {
	if b == nil {
		b = &Baseline{}
	}
	var sb strings.Builder

	sb.WriteString("# 机器基线\n\n")
	fmt.Fprintf(&sb, "- schema：%s ｜ generated_at：%s ｜ tool_version：%s\n\n",
		renderVal(b.Schema), renderVal(b.GeneratedAt), renderVal(b.ToolVersion))

	renderMDSectionHost(&sb, b)
	renderMDSectionCPU(&sb, b)
	renderMDSectionMemory(&sb, b)
	renderMDSectionPCI(&sb, b)
	renderMDSectionNet(&sb, b)
	renderMDSectionDisk(&sb, b)
	renderMDSectionNPU(&sb, b)
	renderMDSectionCANN(&sb, b)
	renderMDSectionUnavailable(&sb, b)
	renderMDSectionHowToRead(&sb, b)

	return []byte(sb.String()), nil
}

func renderMDSectionHost(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 1. 主机与系统\n\n")
	renderMDBullet(sb, "主机名", b.Host.Hostname)

	osName := strings.TrimSpace(b.Host.OSName)
	if v := strings.TrimSpace(b.Host.OSVersion); v != "" {
		osName = strings.TrimSpace(osName + " " + v)
	}
	renderMDBullet(sb, "操作系统", osName)
	renderMDBullet(sb, "内核", b.Host.Kernel)
	renderMDBullet(sb, "架构", b.Host.Arch)
	// DMI identity: on arm64 servers /proc/cpuinfo has no model name, so this is
	// where the machine model is actually recorded.
	renderMDBullet(sb, "整机型号", strings.TrimSpace(b.Host.SystemVendor+" "+b.Host.SystemModel))
	renderMDBullet(sb, "主板", b.Host.BoardName)
	renderMDBullet(sb, "BIOS", b.Host.BIOSVersion)
	fmt.Fprintf(sb, "- 运行时长：`%s` ｜ 启动时间：%s\n",
		renderUptime(b.Host.UptimeSeconds), renderVal(b.Host.BootTime))

	renderMDBullet(sb, "来源", b.Host.Source)
	sb.WriteString("\n")
}

func renderMDSectionCPU(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 2. CPU 与 NUMA\n\n")
	c := b.CPU
	renderMDBullet(sb, "型号", c.Model)
	renderMDBullet(sb, "厂商", c.Vendor)
	fmt.Fprintf(sb, "- 拓扑：%s 路 ｜ %s 核 ｜ %s 线程\n",
		renderCount(c.Sockets), renderCount(c.Cores), renderCount(c.Threads))
	fmt.Fprintf(sb, "- 频率：当前 %s ｜ 最小 %s ｜ 最大 %s\n",
		renderMHz(c.CurFreqMHz), renderMHz(c.MinFreqMHz), renderMHz(c.MaxFreqMHz))

	if len(c.CacheKB) > 0 {
		// Sort the map keys so the report is byte-identical across runs.
		keys := make([]string, 0, len(c.CacheKB))
		for k := range c.CacheKB {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s %s", renderMDCell(k), renderKB(uint64(c.CacheKB[k]))))
		}
		fmt.Fprintf(sb, "- 缓存：%s\n", strings.Join(parts, " ｜ "))
	} else {
		fmt.Fprintf(sb, "- 缓存：%s\n", renderNA)
	}
	renderMDBullet(sb, "来源", c.Source)
	sb.WriteString("\n")

	if len(c.NUMA) == 0 {
		sb.WriteString("未采集到 NUMA 节点信息（见第 10 节）。\n\n")
		return
	}
	rows := make([][]string, 0, len(c.NUMA))
	for _, n := range c.NUMA {
		rows = append(rows, []string{
			strconv.Itoa(n.ID),
			renderMDCell(n.CPUs),
			renderKB(n.MemTotalKB),
			renderKB(n.MemFreeKB),
		})
	}
	renderMDTable(sb, []string{"NUMA 节点", "CPU 列表", "内存总量", "空闲内存"}, rows)
}

func renderMDSectionMemory(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 3. 内存\n\n")
	m := b.Memory
	renderMDBullet(sb, "总内存", renderKB(m.TotalKB))
	renderMDBullet(sb, "可用内存", renderKB(m.AvailableKB))
	renderMDBullet(sb, "空闲内存", renderKB(m.FreeKB))
	fmt.Fprintf(sb, "- Swap：总计 %s ｜ 空闲 %s\n", renderKB(m.SwapTotalKB), renderKB(m.SwapFreeKB))
	renderMDBullet(sb, "来源", m.Source)
	sb.WriteString("\n")

	if len(m.DIMMs) == 0 {
		sb.WriteString("未采集到 DIMM 明细（dmidecode 通常需要 root，容器内不可用）。\n\n")
		return
	}
	rows := make([][]string, 0, len(m.DIMMs))
	for _, d := range m.DIMMs {
		rows = append(rows, []string{
			renderMDCell(d.Locator),
			renderKB(d.SizeMB * 1024),
			renderMDCell(d.Type),
			renderMTs(d.SpeedMTs),
			renderMDCell(d.Rank),
			renderMDCell(d.Serial),
		})
	}
	renderMDTable(sb, []string{"插槽", "容量", "类型", "速率", "Rank", "序列号"}, rows)
}

func renderMDSectionPCI(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 4. PCI 设备\n\n")
	if len(b.PCI) == 0 {
		sb.WriteString("未采集到 PCI 设备（见第 10 节）。\n\n")
		return
	}
	rows := make([][]string, 0, len(b.PCI))
	for _, d := range b.PCI {
		link := strings.TrimSpace(d.LinkSpeed)
		if w := strings.TrimSpace(d.LinkWidth); w != "" {
			link = strings.TrimSpace(link + " x" + w)
		}
		rows = append(rows, []string{
			renderMDCell(d.Slot),
			renderMDCell(strings.TrimSpace(d.VendorID + ":" + d.DeviceID)),
			renderMDCell(d.Class),
			renderMDCell(d.Driver),
			renderMDCell(link),
			renderNUMAID(d.NUMANode),
			renderPCIRole(d),
		})
	}
	renderMDTable(sb, []string{"槽位", "厂商:设备", "类别", "驱动", "链路", "NUMA", "用途"}, rows)
}

func renderMDSectionNet(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 5. 网卡\n\n")
	if len(b.Net) == 0 {
		sb.WriteString("未采集到网卡（见第 10 节）。\n\n")
		return
	}
	rows := make([][]string, 0, len(b.Net))
	for _, n := range b.Net {
		rdma := "否"
		if n.IsRDMA {
			rdma = "是"
			if dev := strings.TrimSpace(n.RDMADevice); dev != "" {
				rdma = "是（" + dev + "）"
			}
		}
		rows = append(rows, []string{
			renderMDCell(n.Name),
			renderMDCell(n.MAC),
			renderMDCell(n.Driver),
			renderMbps(n.SpeedMbps),
			renderMDCell(n.Duplex),
			renderMTU(n.MTU),
			renderMDCell(n.OperState),
			renderNUMAID(n.NUMANode),
			renderMDCell(n.PCISlot),
			renderMDCell(rdma),
		})
	}
	renderMDTable(sb, []string{"名称", "MAC", "驱动", "速率", "双工", "MTU", "状态", "NUMA", "PCI", "RDMA"}, rows)
}

func renderMDSectionDisk(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 6. 磁盘\n\n")
	if len(b.Disk) == 0 {
		sb.WriteString("未采集到块设备（见第 10 节）。\n\n")
		return
	}
	rows := make([][]string, 0, len(b.Disk))
	for _, d := range b.Disk {
		kind := "SSD"
		if d.Rotational {
			kind = "HDD"
		}
		mounts := renderNA
		if len(d.Mounts) > 0 {
			mounts = renderMDCell(strings.Join(d.Mounts, "、"))
		}
		rows = append(rows, []string{
			renderMDCell(d.Name),
			renderMDCell(d.Model),
			renderSizeGB(d.SizeGB),
			kind,
			mounts,
		})
	}
	renderMDTable(sb, []string{"设备", "型号", "容量", "类型", "挂载点"}, rows)
}

func renderMDSectionNPU(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 7. NPU 与 HCCS 拓扑\n\n")
	if !b.NPU.Available {
		fmt.Fprintf(sb, "> NPU 不可用：%s\n\n", renderReason(b.NPU.Reason))
		return
	}

	renderMDBullet(sb, "采集工具", b.NPU.Tool)
	renderMDBullet(sb, "工具版本", b.NPU.ToolVersion)
	renderMDBullet(sb, "驱动版本", b.NPU.DriverVersion)
	renderMDBullet(sb, "来源", b.NPU.Source)
	sb.WriteString("\n")

	if len(b.NPU.Cards) == 0 {
		sb.WriteString("NPU 可用，但未采集到单卡明细（见第 10 节）。\n\n")
	} else {
		rows := make([][]string, 0, len(b.NPU.Cards))
		for _, c := range b.NPU.Cards {
			hbm := renderNA
			switch {
			case c.HBMTotalMB > 0 && c.HBMUsedMB > 0:
				hbm = fmt.Sprintf("%s / %s", renderKB(c.HBMUsedMB*1024), renderKB(c.HBMTotalMB*1024))
			case c.HBMTotalMB > 0:
				hbm = renderKB(c.HBMTotalMB * 1024)
			}
			rows = append(rows, []string{
				strconv.Itoa(c.Index),
				renderMDCell(c.Name),
				renderMDCell(c.Health),
				renderMDCell(c.BusID),
				renderMDCell(c.BoardID),
				renderMDCell(c.FirmwareVer),
				hbm,
				renderCount(c.ChipCount),
				renderNUMAID(c.NUMANode),
			})
		}
		renderMDTable(sb,
			[]string{"卡", "名称", "健康", "BusID", "BoardID", "固件", "HBM", "芯片数", "NUMA"}, rows)
	}

	renderMDTopology(sb, b)
	// NUMA placement is the textual counterpart of the topology diagram: which
	// card and NIC sits on which NUMA domain is the part operators act on.
	if len(b.CPU.NUMA) > 0 {
		sb.WriteString("### NUMA 归属\n\n")
		sb.WriteString("| NUMA | CPU | 内存 | NPU | 网卡 |\n|---:|---|---:|---|---|\n")
		for _, n := range b.CPU.NUMA {
			var npus, nics []string
			for _, c := range b.NPU.Cards {
				if c.NUMANode != nil && *c.NUMANode == n.ID {
					npus = append(npus, renderNPULabel(c.Index))
				}
			}
			for _, nic := range b.Net {
				if nic.NUMANode == nil || *nic.NUMANode != n.ID {
					continue
				}
				name := strings.TrimSpace(nic.Name)
				if name == "" || strings.HasPrefix(name, "lo") || strings.HasPrefix(name, "veth") ||
					strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "bond") || strings.Contains(name, ".") {
					continue
				}
				nics = append(nics, name)
			}
			sb.WriteString(fmt.Sprintf("| %d | %s | %s | %s | %s |\n",
				n.ID, renderVal(n.CPUs), renderKB(n.MemTotalKB),
				renderVal(strings.Join(npus, ", ")), renderVal(strings.Join(nics, ", "))))
		}
		sb.WriteString("\n")
	}

}

// renderMDTopology prints the HCCS peer matrix. The matrix is square, indexed by
// the same card order as the peer table from npu-smi.
func renderMDTopology(sb *strings.Builder, b *Baseline) {
	t := b.NPU.Topology
	if t == nil {
		sb.WriteString("> HCCS 拓扑不可用：未采集到拓扑数据。\n\n")
		return
	}
	if !t.Available {
		fmt.Fprintf(sb, "> HCCS 拓扑不可用：%s\n\n", renderReason(t.Reason))
		return
	}

	n := len(b.NPU.Cards)
	if t.CardCount > n {
		n = t.CardCount
	}
	if len(t.Peer) > n {
		n = len(t.Peer)
	}
	if n == 0 || len(t.Peer) == 0 {
		sb.WriteString("> HCCS 拓扑不可用：peer 矩阵为空。\n\n")
		return
	}

	headers := make([]string, 0, n+1)
	headers = append(headers, "源＼目标")
	for i := 0; i < n; i++ {
		headers = append(headers, renderNPULabel(i))
	}
	rows := make([][]string, 0, n)
	for i := 0; i < n; i++ {
		row := make([]string, 0, n+1)
		row = append(row, "**"+renderNPULabel(i)+"**")
		for j := 0; j < n; j++ {
			if i == j {
				row = append(row, "—")
				continue
			}
			peer, _ := renderPeerAt(t.Peer, i, j)
			row = append(row, renderMDCell(peer))
		}
		rows = append(rows, row)
	}
	renderMDTable(sb, headers, rows)

	if len(t.LinkSpeed) > 0 {
		parts := make([]string, 0, len(t.LinkSpeed))
		for i, v := range t.LinkSpeed {
			// npu-smi does not document a unit for the hccs link-speed array,
			// so print the raw value instead of inventing GB/s.
			parts = append(parts, fmt.Sprintf("%s 原始值 %d", renderNPULabel(i), v))
		}
		fmt.Fprintf(sb, "- HCCS 链路速率：%s\n", strings.Join(parts, " ｜ "))
	}
	if len(t.LaneMode) > 0 {
		parts := make([]string, 0, len(t.LaneMode))
		for i, v := range t.LaneMode {
			parts = append(parts, fmt.Sprintf("%s lane 模式 %d", renderNPULabel(i), v))
		}
		fmt.Fprintf(sb, "- HCCS lane 模式：%s\n", strings.Join(parts, " ｜ "))
	}
	sb.WriteString("\n")
}

func renderMDSectionCANN(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 8. CANN 软件栈\n\n")
	c := b.CANN
	renderMDBullet(sb, "Toolkit 版本", c.ToolkitVersion)
	renderMDBullet(sb, "驱动版本", c.DriverVersion)
	renderMDBullet(sb, "固件版本", c.FirmwareVersion)
	renderMDBullet(sb, "ASCEND_HOME", c.AscendHome)
	renderMDBullet(sb, "版本文件", c.VersionFile)
	renderMDBullet(sb, "来源", c.Source)
	if c.ToolkitVersion == "" && c.DriverVersion == "" && c.FirmwareVersion == "" &&
		c.AscendHome == "" && c.VersionFile == "" {
		sb.WriteString("\n未采集到 CANN 版本信息（见第 10 节）。\n")
	}
	sb.WriteString("\n")
}

func renderMDSectionUnavailable(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 9. 不可用项\n\n")
	if len(b.Unavailable) == 0 {
		sb.WriteString("无。采集器没有登记任何不可用项。\n\n")
	} else {
		rows := make([][]string, 0, len(b.Unavailable))
		for _, u := range b.Unavailable {
			rows = append(rows, []string{
				renderMDCell(u.Section),
				renderMDCell(u.Field),
				renderMDCell(u.Reason),
			})
		}
		renderMDTable(sb, []string{"章节", "字段", "原因"}, rows)
	}

	if len(b.Warnings) > 0 {
		sb.WriteString("### 采集告警\n\n")
		for _, w := range b.Warnings {
			fmt.Fprintf(sb, "- %s\n", renderMDCell(w))
		}
		sb.WriteString("\n")
	}
}

func renderMDSectionHowToRead(sb *strings.Builder, b *Baseline) {
	sb.WriteString("## 怎么看\n\n")
	sb.WriteString("- 每个字段都有来源：各节的“来源”一行、JSON 的 `source` 字段，或者第 10 节的原因，说明数据来自 procfs、sysfs、npu-smi、lspci、ethtool 还是 dmidecode；没有来源的数字不会出现在这里。\n")
	sb.WriteString("- unavailable 不等于 0：表中的 `—` 和第 10 节表示“无法采集、没有权限或设备不存在”，绝不表示容量、数量或速率为零。\n")
	sb.WriteString("- 脱敏：MAC 与 DIMM 序列号默认只保留末 4 位（形如 `****a1b2`），既能对照物理标签，又不泄露整机资产信息。\n")
	sb.WriteString("- 本文件是只读快照，生成过程不修改被观测系统；需要机器可读版本时请使用同一份 `Baseline` 的 JSON 输出。\n")
	if b != nil && b.Schema != "" {
		fmt.Fprintf(sb, "\n> 文档 schema：`%s`。\n", strings.ReplaceAll(b.Schema, "`", "'"))
	}
}

// --- Markdown primitives -----------------------------------------------------

// renderVal renders a scalar in a bullet: back-quoted when present.
func renderVal(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return renderNA
	}
	return "`" + strings.ReplaceAll(s, "`", "'") + "`"
}

// renderMDCell makes a value safe inside a Markdown table cell.
func renderMDCell(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return renderNA
	}
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	return s
}

func renderMDBullet(sb *strings.Builder, label, value string) {
	fmt.Fprintf(sb, "- %s：%s\n", label, renderVal(value))
}

func renderMDTable(sb *strings.Builder, headers []string, rows [][]string) {
	sb.WriteString("| " + strings.Join(headers, " | ") + " |\n")
	sb.WriteString("|" + strings.Repeat("---|", len(headers)) + "\n")
	for _, row := range rows {
		sb.WriteString("| " + strings.Join(row, " | ") + " |\n")
	}
	sb.WriteString("\n")
}

func renderReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "采集器未写入原因"
	}
	return renderMDCell(reason)
}

func renderCount(n int) string {
	if n <= 0 {
		return renderNA
	}
	return strconv.Itoa(n)
}

func renderMHz(mhz int) string {
	if mhz <= 0 {
		return renderNA
	}
	return fmt.Sprintf("%d MHz", mhz)
}

func renderMTs(mts int) string {
	if mts <= 0 {
		return renderNA
	}
	return fmt.Sprintf("%d MT/s", mts)
}

func renderMTU(mtu int) string {
	if mtu <= 0 {
		return renderNA
	}
	return strconv.Itoa(mtu)
}

func renderMbps(mbps int64) string {
	if mbps <= 0 {
		return renderNA
	}
	return fmt.Sprintf("%d Mb/s", mbps)
}

// renderNUMAID renders a NUMA node id. Negative ids are how sysfs reports
// "no affinity", so they must not be printed as a real node.
func renderNUMAID(id *int) string {
	if id == nil || *id < 0 {
		return renderNA
	}
	return strconv.Itoa(*id)
}

// renderKB renders a KiB count in the largest binary unit that fits.
func renderKB(kb uint64) string {
	if kb == 0 {
		return renderNA
	}
	units := []struct {
		size uint64 // in KiB
		name string
	}{
		{1 << 30, "TiB"},
		{1 << 20, "GiB"},
		{1 << 10, "MiB"},
		{1, "KiB"},
	}
	for _, u := range units {
		if kb < u.size {
			continue
		}
		v := float64(kb) / float64(u.size)
		if v >= 100 || math.Abs(v-math.Round(v)) < 1e-9 {
			return fmt.Sprintf("%.0f %s", v, u.name)
		}
		return fmt.Sprintf("%.1f %s", v, u.name)
	}
	return fmt.Sprintf("%d KiB", kb)
}

func renderSizeGB(gb float64) string {
	if gb <= 0 {
		return renderNA
	}
	if math.Abs(gb-math.Round(gb)) < 1e-9 {
		return fmt.Sprintf("%.0f GB", gb)
	}
	return fmt.Sprintf("%.1f GB", gb)
}

// renderUptime renders a duration in days/hours/minutes, or NA when unknown.
func renderUptime(seconds uint64) string {
	if seconds == 0 {
		return renderNA
	}
	days := seconds / 86400
	hours := (seconds % 86400) / 3600
	mins := (seconds % 3600) / 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

func renderPCIRole(d PCIDevice) string {
	var roles []string
	if d.IsNPU {
		roles = append(roles, "NPU")
	}
	if d.IsNet {
		roles = append(roles, "网卡")
	}
	if d.IsStorage {
		roles = append(roles, "存储")
	}
	if len(roles) == 0 {
		return "其他"
	}
	return strings.Join(roles, "+")
}

// renderNPULabel is the node label used by both the matrix and the SVG. It
// follows the peer-matrix index, which matches the npu-smi card index.
func renderNPULabel(i int) string {
	return fmt.Sprintf("NPU-%d", i)
}

// renderPeerAt returns Peer[i][j] and whether it was present and non-empty.
func renderPeerAt(peer [][]string, i, j int) (string, bool) {
	if i < 0 || j < 0 || i >= len(peer) || j >= len(peer[i]) {
		return "", false
	}
	v := strings.TrimSpace(peer[i][j])
	if v == "" {
		return "", false
	}
	return v, true
}

// ---------------------------------------------------------------------------
// HTML
// ---------------------------------------------------------------------------

// renderHTMLStyle is the whole stylesheet: no external CSS, no JS, no fonts
// fetched from anywhere. Colours match the project's other offline reports.
const renderHTMLStyle = `:root{--bg:#050b14;--panel:#081321;--border:#243653;--text:#dbe7f8;--muted:#7890ae;--accent:#4cc9f0;--ok:#43e0a0;--warn:#ffc760;--bad:#ff7a9c}
*{box-sizing:border-box}
html,body{margin:0;padding:0}
body{background:radial-gradient(1100px 560px at 18% -8%,#0b1c30 0%,var(--bg) 58%) no-repeat,var(--bg);color:var(--text);font:14px/1.65 "Segoe UI","Noto Sans SC","Microsoft YaHei",system-ui,sans-serif;padding:26px 18px 56px}
.wrap{max-width:1180px;margin:0 auto}
.hero{display:flex;align-items:flex-start;justify-content:space-between;gap:18px;padding:22px 24px;border:1px solid var(--border);border-radius:14px;background:linear-gradient(158deg,#0b1a2c,#081321 62%)}
.eyebrow{font-size:11px;letter-spacing:.16em;text-transform:uppercase;color:var(--accent);opacity:.9}
.hero h1{margin:6px 0 5px;font-size:26px;font-weight:650}
.sub{color:var(--muted);font-size:13px}
.badge{display:inline-block;padding:3px 10px;border-radius:999px;font-size:11px;letter-spacing:.07em;border:1px solid var(--border);color:var(--muted);white-space:nowrap}
.badge-redacted{color:var(--warn);border-color:#5a4620;background:#1a1408}
.kv{display:grid;grid-template-columns:repeat(auto-fit,minmax(210px,1fr));gap:12px 20px;margin:16px 0 0;padding:16px 20px;border:1px solid var(--border);border-radius:12px;background:var(--panel)}
.kv-item{min-width:0}
.kv-key{color:var(--muted);font-size:11px;letter-spacing:.09em;text-transform:uppercase;margin-bottom:2px}
.kv-val{font-size:14px;word-break:break-all}
section.card{margin:20px 0 0;padding:18px 22px 20px;border:1px solid var(--border);border-radius:12px;background:var(--panel)}
section.card>h2{display:flex;align-items:center;gap:10px;margin:0 0 14px;font-size:16px;font-weight:600}
h2 .num{display:inline-flex;align-items:center;justify-content:center;min-width:24px;height:24px;padding:0 7px;border-radius:7px;background:rgba(76,201,240,.12);color:var(--accent);font-size:12px}
table{width:100%;border-collapse:collapse;margin:10px 0 4px;font-size:13px}
th,td{padding:7px 10px;border-bottom:1px solid var(--border);text-align:left;vertical-align:top}
th{color:var(--muted);font-weight:600;font-size:11px;letter-spacing:.07em;text-transform:uppercase;background:rgba(36,54,83,.25);white-space:nowrap}
tbody tr:hover{background:rgba(76,201,240,.05)}
.mono,td.mono{font-family:"Cascadia Code",Consolas,"SFMono-Regular",monospace;font-size:12px}
ul.bullets{margin:6px 0 2px;padding-left:18px}
ul.bullets li{margin:3px 0}
.notice{border:1px solid #5a2338;background:#160a12;border-radius:10px;padding:12px 14px;margin:10px 0}
.notice-title{color:var(--bad);font-weight:600;margin-bottom:4px}
.notice-body{font-size:13px;opacity:.92}
.notice.info{border-color:#1d4152;background:#071a22}
.notice.info .notice-title{color:var(--accent)}
.figcap{color:var(--muted);font-size:12px;margin:8px 0 2px}
svg.topo{display:block;width:100%;height:auto;margin:6px 0 4px;border:1px solid var(--border);border-radius:10px;background:#040a12}
svg.topo .npu-ring{fill:#0a1a2a;stroke:#243653;stroke-width:1.6}
svg.topo g.npu-node:hover .npu-ring{stroke:var(--accent)}
svg.topo text{font-family:"Segoe UI","Noto Sans SC","Microsoft YaHei",system-ui,sans-serif;text-anchor:middle}
svg.topo .npu-id{fill:#dbe7f8;font-size:15px;font-weight:700}
svg.topo .npu-name{fill:#7890ae;font-size:11px}
svg.topo .npu-health{fill:#43e0a0;font-size:11px}
svg.topo .npu-health.warn{fill:#ffc760}
svg.topo .npu-health.bad{fill:#ff7a9c}
/* Whole-machine topology: NUMA panels with their attached devices. */
svg.topo .topo-title{fill:#dbe7f8;font-size:16px;font-weight:700}
svg.topo .topo-sub{fill:#7890ae;font-size:11.5px}
svg.topo .topo-panel{fill:#081321;stroke:#243653;stroke-width:1;fill-opacity:.96}
svg.topo .topo-node-title{fill:#9fe8ff;font-size:12.5px;font-weight:600}
svg.topo .topo-node-sub{fill:#7890ae;font-size:10.5px}
svg.topo .topo-chip-text{font-size:10.5px;fill:#dbe7f8;text-anchor:start}
svg.topo .topo-title,svg.topo .topo-sub,svg.topo .topo-node-title,svg.topo .topo-node-sub,svg.topo .topo-legend{text-anchor:start}
svg.topo .topo-legend{fill:#7890ae;font-size:10.5px}
svg.topo .topo-chip-npu rect{fill:#0f2d43;stroke:#4cc9f0;stroke-width:1.2}
svg.topo .topo-chip-rdma rect{fill:#2a2213;stroke:#ffb703;stroke-width:1.2}
svg.topo .topo-chip-nic rect{fill:#141c2a;stroke:#7890ae;stroke-width:1}
svg.topo .topo-chip-npu:hover rect{stroke:#9fe8ff}
svg.topo .topo-chip-rdma:hover rect{stroke:#ffd166}
.legend{display:flex;gap:20px;flex-wrap:wrap;color:var(--muted);font-size:12px;margin:6px 0 2px}
.legend i{display:inline-block;width:26px;height:0;border-top:3px solid var(--accent);vertical-align:middle;margin-right:7px}
.legend i.lg-dash{border-top-style:dashed;border-top-color:var(--muted)}
footer.foot{margin:26px 0 0;color:var(--muted);font-size:12px;text-align:center;line-height:1.9}
@media (max-width:640px){body{padding:16px 10px 40px}section.card{padding:14px 14px 16px}table{font-size:12px}}`

// RenderHTML returns a single-file offline HTML report. All CSS is inline, no
// script is emitted, and every collected string is escaped before it is
// written, because card names and driver strings come from the machine.
func RenderHTML(b *Baseline) ([]byte, error) {
	if b == nil {
		b = &Baseline{}
	}
	var sb strings.Builder

	sb.WriteString("<!doctype html>\n<html lang=\"zh-CN\">\n<head>\n<meta charset=\"utf-8\">\n")
	sb.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n")
	fmt.Fprintf(&sb, "<title>机器基线 · %s</title>\n", renderHScalar(b.Host.Hostname, "unknown"))
	sb.WriteString("<style>\n")
	sb.WriteString(renderHTMLStyle)
	sb.WriteString("\n</style>\n</head>\n<body>\n<div class=\"wrap\">\n")

	renderHTMLHero(&sb, b)

	renderHTMLSectionHost(&sb, b)
	renderHTMLSectionCPU(&sb, b)
	renderHTMLSectionMemory(&sb, b)
	renderHTMLSectionPCI(&sb, b)
	renderHTMLSectionNet(&sb, b)
	renderHTMLSectionDisk(&sb, b)
	renderHTMLSectionNPU(&sb, b)
	renderHTMLSectionCANN(&sb, b)
	renderHTMLSectionUnavailable(&sb, b)

	fmt.Fprintf(&sb, "<footer class=\"foot\">cann-ebpf 机器基线快照 ｜ schema %s ｜ 生成于 %s<br>每个字段都有采集来源；unavailable 不等于 0。本文件为只读派生报告，不修改被观测系统。</footer>\n",
		renderHScalar(b.Schema, renderNA), renderHScalar(b.GeneratedAt, renderNA))
	sb.WriteString("</div>\n</body>\n</html>\n")
	return []byte(sb.String()), nil
}

func renderHTMLHero(sb *strings.Builder, b *Baseline) {
	sb.WriteString("<header class=\"hero\">\n  <div class=\"hero-main\">\n")
	fmt.Fprintf(sb, "    <div class=\"eyebrow\">%s</div>\n", renderHScalar(b.Schema, "schema 未知"))
	sb.WriteString("    <h1>机器基线</h1>\n")
	fmt.Fprintf(sb, "    <div class=\"sub\">生成时间 %s ｜ 工具版本 %s</div>\n",
		renderHScalar(b.GeneratedAt, renderNA), renderHScalar(b.ToolVersion, renderNA))
	sb.WriteString("  </div>\n")
	if renderIsRedacted(b) {
		sb.WriteString("  <div class=\"badges\"><span class=\"badge badge-redacted\">redacted</span></div>\n")
	}
	sb.WriteString("</header>\n")

	sb.WriteString("<div class=\"kv\">\n")
	renderHTMLKV(sb, "主机名", b.Host.Hostname)
	renderHTMLKV(sb, "操作系统", strings.TrimSpace(b.Host.OSName+" "+b.Host.OSVersion))
	renderHTMLKV(sb, "内核", b.Host.Kernel)
	renderHTMLKV(sb, "架构", b.Host.Arch)
	renderHTMLKV(sb, "整机型号", strings.TrimSpace(b.Host.SystemVendor+" "+b.Host.SystemModel))
	renderHTMLKV(sb, "主板", b.Host.BoardName)
	renderHTMLKV(sb, "BIOS", b.Host.BIOSVersion)
	renderHTMLKV(sb, "CANN 版本", b.CANN.ToolkitVersion)
	renderHTMLKV(sb, "驱动版本", renderFirst(b.CANN.DriverVersion, b.NPU.DriverVersion))
	sb.WriteString("</div>\n")
}

func renderHTMLSectionOpen(sb *strings.Builder, num, title string) {
	fmt.Fprintf(sb, "<section class=\"card\">\n<h2><span class=\"num\">%s</span>%s</h2>\n",
		html.EscapeString(num), html.EscapeString(title))
}

func renderHTMLSectionClose(sb *strings.Builder) {
	sb.WriteString("</section>\n")
}

func renderHTMLSectionHost(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "1", "主机与系统")
	sb.WriteString("<div class=\"kv\">\n")
	renderHTMLKV(sb, "主机名", b.Host.Hostname)
	renderHTMLKV(sb, "操作系统", strings.TrimSpace(b.Host.OSName+" "+b.Host.OSVersion))
	renderHTMLKV(sb, "内核", b.Host.Kernel)
	renderHTMLKV(sb, "架构", b.Host.Arch)
	renderHTMLKV(sb, "运行时长", renderUptime(b.Host.UptimeSeconds))
	renderHTMLKV(sb, "启动时间", b.Host.BootTime)
	renderHTMLKV(sb, "来源", b.Host.Source)
	sb.WriteString("</div>\n")
	renderHTMLSectionClose(sb)
}

func renderHTMLSectionCPU(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "2", "CPU 与 NUMA")
	c := b.CPU
	sb.WriteString("<div class=\"kv\">\n")
	renderHTMLKV(sb, "型号", c.Model)
	renderHTMLKV(sb, "厂商", c.Vendor)
	renderHTMLKV(sb, "路数", renderCount(c.Sockets))
	renderHTMLKV(sb, "核心数", renderCount(c.Cores))
	renderHTMLKV(sb, "线程数", renderCount(c.Threads))
	renderHTMLKV(sb, "当前频率", renderMHz(c.CurFreqMHz))
	renderHTMLKV(sb, "最小频率", renderMHz(c.MinFreqMHz))
	renderHTMLKV(sb, "最大频率", renderMHz(c.MaxFreqMHz))
	renderHTMLKV(sb, "来源", c.Source)
	sb.WriteString("</div>\n")

	if len(c.CacheKB) > 0 {
		keys := make([]string, 0, len(c.CacheKB))
		for k := range c.CacheKB {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		rows := make([][]string, 0, len(keys))
		for _, k := range keys {
			rows = append(rows, []string{k, renderKB(uint64(c.CacheKB[k]))})
		}
		renderHTMLTable(sb, []string{"缓存层级", "容量"}, rows)
	} else {
		renderHTMLNoticeInfo(sb, "缓存明细不可用", "未采集到缓存层级信息。")
	}

	if len(c.NUMA) == 0 {
		renderHTMLNoticeInfo(sb, "NUMA 信息不可用", "未采集到 NUMA 节点信息，无法判断 CPU 与 NPU 的 NUMA 亲和性。")
	} else {
		rows := make([][]string, 0, len(c.NUMA))
		for _, n := range c.NUMA {
			rows = append(rows, []string{
				strconv.Itoa(n.ID),
				renderStr(n.CPUs),
				renderKB(n.MemTotalKB),
				renderKB(n.MemFreeKB),
			})
		}
		renderHTMLTable(sb, []string{"NUMA 节点", "CPU 列表", "内存总量", "空闲内存"}, rows)
	}
	renderHTMLSectionClose(sb)
}

func renderHTMLSectionMemory(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "3", "内存")
	m := b.Memory
	sb.WriteString("<div class=\"kv\">\n")
	renderHTMLKV(sb, "总内存", renderKB(m.TotalKB))
	renderHTMLKV(sb, "可用内存", renderKB(m.AvailableKB))
	renderHTMLKV(sb, "空闲内存", renderKB(m.FreeKB))
	renderHTMLKV(sb, "Swap 总量", renderKB(m.SwapTotalKB))
	renderHTMLKV(sb, "Swap 空闲", renderKB(m.SwapFreeKB))
	renderHTMLKV(sb, "来源", m.Source)
	sb.WriteString("</div>\n")

	if len(m.DIMMs) == 0 {
		renderHTMLNoticeInfo(sb, "DIMM 明细不可用", "未采集到内存条明细；dmidecode 通常需要 root，容器内一般不可用。")
	} else {
		rows := make([][]string, 0, len(m.DIMMs))
		for _, d := range m.DIMMs {
			rows = append(rows, []string{
				renderStr(d.Locator),
				renderKB(d.SizeMB * 1024),
				renderStr(d.Type),
				renderMTs(d.SpeedMTs),
				renderStr(d.Rank),
				renderStr(d.Serial),
			})
		}
		renderHTMLTable(sb, []string{"插槽", "容量", "类型", "速率", "Rank", "序列号"}, rows)
	}
	renderHTMLSectionClose(sb)
}

func renderHTMLSectionPCI(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "4", "PCI 设备")
	if len(b.PCI) == 0 {
		renderHTMLNoticeInfo(sb, "PCI 设备不可用", "未采集到 PCI 设备列表。")
		renderHTMLSectionClose(sb)
		return
	}
	rows := make([][]string, 0, len(b.PCI))
	for _, d := range b.PCI {
		link := strings.TrimSpace(d.LinkSpeed)
		if w := strings.TrimSpace(d.LinkWidth); w != "" {
			link = strings.TrimSpace(link + " x" + w)
		}
		rows = append(rows, []string{
			renderStr(d.Slot),
			renderStr(strings.TrimSpace(d.VendorID + ":" + d.DeviceID)),
			renderStr(d.Class),
			renderStr(d.Driver),
			renderStr(link),
			renderNUMAID(d.NUMANode),
			renderPCIRole(d),
		})
	}
	renderHTMLTable(sb, []string{"槽位", "厂商:设备", "类别", "驱动", "链路", "NUMA", "用途"}, rows)
	renderHTMLSectionClose(sb)
}

func renderHTMLSectionNet(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "5", "网卡")
	if len(b.Net) == 0 {
		renderHTMLNoticeInfo(sb, "网卡不可用", "未采集到网络接口。")
		renderHTMLSectionClose(sb)
		return
	}
	rows := make([][]string, 0, len(b.Net))
	for _, n := range b.Net {
		rdma := "否"
		if n.IsRDMA {
			rdma = "是"
			if dev := strings.TrimSpace(n.RDMADevice); dev != "" {
				rdma = "是（" + dev + "）"
			}
		}
		rows = append(rows, []string{
			renderStr(n.Name),
			renderStr(n.MAC),
			renderStr(n.Driver),
			renderMbps(n.SpeedMbps),
			renderStr(n.Duplex),
			renderMTU(n.MTU),
			renderStr(n.OperState),
			renderNUMAID(n.NUMANode),
			renderStr(n.PCISlot),
			rdma,
		})
	}
	renderHTMLTable(sb, []string{"名称", "MAC", "驱动", "速率", "双工", "MTU", "状态", "NUMA", "PCI", "RDMA"}, rows)
	renderHTMLSectionClose(sb)
}

func renderHTMLSectionDisk(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "6", "磁盘")
	if len(b.Disk) == 0 {
		renderHTMLNoticeInfo(sb, "块设备不可用", "未采集到块设备列表。")
		renderHTMLSectionClose(sb)
		return
	}
	rows := make([][]string, 0, len(b.Disk))
	for _, d := range b.Disk {
		kind := "SSD"
		if d.Rotational {
			kind = "HDD"
		}
		mounts := renderNA
		if len(d.Mounts) > 0 {
			mounts = strings.Join(d.Mounts, "、")
		}
		rows = append(rows, []string{
			renderStr(d.Name),
			renderStr(d.Model),
			renderSizeGB(d.SizeGB),
			kind,
			mounts,
		})
	}
	renderHTMLTable(sb, []string{"设备", "型号", "容量", "类型", "挂载点"}, rows)
	renderHTMLSectionClose(sb)
}

func renderHTMLSectionNPU(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "7", "NPU 与 HCCS 拓扑")
	if !b.NPU.Available {
		renderHTMLNotice(sb, "NPU 不可用",
			"未能采集到 NPU 信息："+renderReasonPlain(b.NPU.Reason)+
				"。因此本报告不展示 HCCS 拓扑图，也不以 0 张卡代替未知。")
		renderHTMLSectionClose(sb)
		return
	}

	sb.WriteString("<div class=\"kv\">\n")
	renderHTMLKV(sb, "采集工具", b.NPU.Tool)
	renderHTMLKV(sb, "工具版本", b.NPU.ToolVersion)
	renderHTMLKV(sb, "驱动版本", b.NPU.DriverVersion)
	renderHTMLKV(sb, "来源", b.NPU.Source)
	sb.WriteString("</div>\n")

	if svg := renderTopologySVG(b); svg != "" {
		sb.WriteString(svg)
	} else {
		renderHTMLNoticeInfo(sb, "无可绘制的 NPU 卡片", "NPU 采集标记为可用，但卡片列表为空。")
	}

	if len(b.NPU.Cards) > 0 {
		rows := make([][]string, 0, len(b.NPU.Cards))
		for _, c := range b.NPU.Cards {
			hbm := renderNA
			switch {
			case c.HBMTotalMB > 0 && c.HBMUsedMB > 0:
				hbm = fmt.Sprintf("%s / %s", renderKB(c.HBMUsedMB*1024), renderKB(c.HBMTotalMB*1024))
			case c.HBMTotalMB > 0:
				hbm = renderKB(c.HBMTotalMB * 1024)
			}
			rows = append(rows, []string{
				strconv.Itoa(c.Index),
				renderStr(c.Name),
				renderStr(c.Health),
				renderStr(c.BusID),
				renderStr(c.BoardID),
				renderStr(c.FirmwareVer),
				hbm,
				renderCount(c.ChipCount),
				renderNUMAID(c.NUMANode),
			})
		}
		renderHTMLTable(sb,
			[]string{"卡", "名称", "健康", "BusID", "BoardID", "固件", "HBM", "芯片数", "NUMA"}, rows)
	}

	t := b.NPU.Topology
	switch {
	case t == nil:
		renderHTMLNoticeInfo(sb, "HCCS 拓扑不可用", "未采集到拓扑数据。")
	case !t.Available:
		renderHTMLNoticeInfo(sb, "HCCS 拓扑不可用", renderReasonPlain(t.Reason))
	case len(t.Peer) == 0:
		renderHTMLNoticeInfo(sb, "HCCS 拓扑不可用", "peer 矩阵为空，npu-smi 未返回卡间链路表。")
	}
	renderHTMLSectionClose(sb)
}

func renderHTMLSectionCANN(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "8", "CANN 软件栈")
	c := b.CANN
	sb.WriteString("<div class=\"kv\">\n")
	renderHTMLKV(sb, "Toolkit 版本", c.ToolkitVersion)
	renderHTMLKV(sb, "驱动版本", c.DriverVersion)
	renderHTMLKV(sb, "固件版本", c.FirmwareVersion)
	renderHTMLKV(sb, "ASCEND_HOME", c.AscendHome)
	renderHTMLKV(sb, "版本文件", c.VersionFile)
	renderHTMLKV(sb, "来源", c.Source)
	sb.WriteString("</div>\n")
	if c.ToolkitVersion == "" && c.DriverVersion == "" && c.FirmwareVersion == "" &&
		c.AscendHome == "" && c.VersionFile == "" {
		renderHTMLNoticeInfo(sb, "CANN 信息不可用", "未找到 CANN 安装目录或版本文件。")
	}
	renderHTMLSectionClose(sb)
}

func renderHTMLSectionUnavailable(sb *strings.Builder, b *Baseline) {
	renderHTMLSectionOpen(sb, "9", "不可用项")
	if len(b.Unavailable) == 0 {
		sb.WriteString("<p class=\"figcap\">无。采集器没有登记任何不可用项。</p>\n")
	} else {
		rows := make([][]string, 0, len(b.Unavailable))
		for _, u := range b.Unavailable {
			rows = append(rows, []string{u.Section, renderStr(u.Field), u.Reason})
		}
		renderHTMLTable(sb, []string{"章节", "字段", "原因"}, rows)
	}
	if len(b.Warnings) > 0 {
		sb.WriteString("<ul class=\"bullets\">\n")
		for _, w := range b.Warnings {
			fmt.Fprintf(sb, "<li>%s</li>\n", renderHText(w))
		}
		sb.WriteString("</ul>\n")
	}
	renderHTMLSectionClose(sb)
}

// ---------------------------------------------------------------------------
// HTML topology (SVG)
// ---------------------------------------------------------------------------

// renderTopologySVG draws one node per card plus one line per peer entry. The
// geometry is computed in Go so the file needs no JavaScript and no charting
// library: an eight-card server gets two rows of four, smaller machines get a
// circle, and bigger ones fall back to a tight four-column grid.
// renderTopologySVG draws the whole machine layout: CPU sockets and NUMA
// domains, the memory and devices attached to each NUMA node, and the HCCS
// links between NPU cards. It answers "how is this box wired", which the
// card-to-card-only diagram could not.
//
// Layout: one panel per NUMA node (4 per row), devices listed inside the panel
// they belong to, HCCS edges drawn between the NPU chips they connect.
func renderTopologySVG(b *Baseline) string {
	type chip struct {
		label  string // "NPU-3" or "enp61s0f0"
		detail string // bus id / speed
		kind   string // npu | nic | rdma
		x, y   float64
		card   int // NPU index, -1 for NICs
	}

	type panel struct {
		node  int
		known bool
		cpus  string
		memKB uint64
		chips []chip
		x, y  float64
		w, h  float64
	}

	// Group devices by NUMA node. A nil NUMA node (unknown) goes to a trailing
	// "unknown" panel rather than being silently dropped.
	byNode := map[int]*panel{}
	unknown := &panel{node: -1}
	for _, n := range b.CPU.NUMA {
		p := &panel{node: n.ID, known: true, cpus: strings.TrimSpace(n.CPUs), memKB: n.MemTotalKB}
		byNode[n.ID] = p
	}
	addChip := func(node *int, c chip) {
		var p *panel
		if node == nil {
			p = unknown
		} else if existing, ok := byNode[*node]; ok {
			p = existing
		} else {
			// Device reports a NUMA node the CPU section did not list: still show
			// it, so the reader sees a real attachment rather than nothing.
			p = &panel{node: *node, known: true}
			byNode[*node] = p
		}
		p.chips = append(p.chips, c)
	}

	for _, card := range b.NPU.Cards {
		addChip(card.NUMANode, chip{
			label:  renderNPULabel(card.Index),
			detail: strings.TrimSpace(card.BusID),
			kind:   "npu",
			card:   card.Index,
		})
	}
	for _, nic := range b.Net {
		name := strings.TrimSpace(nic.Name)
		if name == "" || strings.HasPrefix(name, "lo") || strings.HasPrefix(name, "veth") ||
			strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "bond") ||
			strings.Contains(name, ".") {
			// Only physical interfaces carry a NUMA attachment and are useful here.
			continue
		}
		if nic.NUMANode == nil {
			continue
		}
		kind := "nic"
		if nic.IsRDMA {
			kind = "rdma"
		}
		detail := ""
		if nic.SpeedMbps > 0 {
			detail = fmt.Sprintf("%d Gb/s", nic.SpeedMbps/1000)
			if nic.SpeedMbps%1000 != 0 {
				detail = fmt.Sprintf("%d Mb/s", nic.SpeedMbps)
			}
		}
		addChip(nic.NUMANode, chip{label: name, detail: detail, kind: kind, card: -1})
	}

	// Deterministic panel order: known nodes ascending, then the unknown panel.
	nodes := make([]int, 0, len(byNode))
	for id := range byNode {
		nodes = append(nodes, id)
	}
	sort.Ints(nodes)
	panels := make([]*panel, 0, len(nodes)+1)
	for _, id := range nodes {
		panels = append(panels, byNode[id])
	}
	if len(unknown.chips) > 0 {
		panels = append(panels, unknown)
	}
	if len(panels) == 0 {
		return ""
	}

	const (
		svgW    = 1040.0
		margin  = 14.0
		gapX    = 12.0
		topY    = 62.0
		panelH  = 252.0
		gapY    = 12.0
		chipH   = 22.0
		chipGap = 4.0
	)
	cols := len(panels)
	if cols > 4 {
		cols = 4
	}
	panelW := (svgW - 2*margin - float64(cols-1)*gapX) / float64(cols)
	rows := (len(panels) + cols - 1) / cols
	svgH := topY + float64(rows)*panelH + float64(rows-1)*gapY + 26

	for i, p := range panels {
		p.w = panelW
		p.h = panelH
		p.x = margin + float64(i%cols)*(panelW+gapX)
		p.y = topY + float64(i/cols)*(panelH+gapY)
	}

	// Assign chip positions inside each panel.
	centers := map[int]renderPoint{} // NPU index -> chip centre
	for _, p := range panels {
		y := p.y + 44
		for i := range p.chips {
			c := &p.chips[i]
			c.x = p.x + 10
			c.y = y
			if c.kind == "npu" {
				centers[c.card] = renderPoint{x: c.x + 34, y: c.y + chipH/2}
			}
			y += chipH + chipGap
			if y+chipH > p.y+p.h-8 {
				// The panel is full; remaining devices are summarised by the
				// "+N" marker drawn below.
				p.chips = p.chips[:i+1]
				break
			}
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "<svg class=\"topo\" viewBox=\"0 0 %.0f %.0f\" width=\"100%%\" role=\"img\" aria-label=\"机器拓扑\">\n", svgW, svgH)

	// Header strip: chassis identity.
	title := strings.TrimSpace(b.Host.SystemVendor + " " + b.Host.SystemModel)
	if title == "" {
		title = b.Host.Hostname
	}
	if title == "" {
		title = "机器拓扑"
	}
	fmt.Fprintf(&sb, "<text x=\"%.1f\" y=\"20\" class=\"topo-title\">%s</text>\n", margin, html.EscapeString(title))
	cpuLine := fmt.Sprintf("%d socket · %d core · %d NUMA", b.CPU.Sockets, b.CPU.Cores, len(b.CPU.NUMA))
	if b.CPU.Model != "" {
		cpuLine = b.CPU.Model + " ｜ " + cpuLine
	}
	fmt.Fprintf(&sb, "<text x=\"%.1f\" y=\"38\" class=\"topo-sub\">%s</text>\n", margin, html.EscapeString(cpuLine))

	// Panels (background + header) first, then edges, then chips on top.
	for _, p := range panels {
		name := fmt.Sprintf("NUMA %d", p.node)
		if !p.known {
			name = "NUMA 未知"
		}
		fmt.Fprintf(&sb, "<g class=\"topo-node\"><title>%s</title>\n", html.EscapeString(name))
		fmt.Fprintf(&sb, "<rect x=\"%.1f\" y=\"%.1f\" width=\"%.1f\" height=\"%.1f\" rx=\"8\" class=\"topo-panel\"/>\n",
			p.x, p.y, p.w, p.h)
		fmt.Fprintf(&sb, "<text x=\"%.1f\" y=\"%.1f\" class=\"topo-node-title\">%s</text>\n",
			p.x+10, p.y+20, html.EscapeString(name))
		sub := ""
		if p.cpus != "" {
			sub = "CPU " + p.cpus
		}
		if p.memKB > 0 {
			if sub != "" {
				sub += " ｜ "
			}
			sub += renderKB(p.memKB)
		}
		if sub != "" {
			fmt.Fprintf(&sb, "<text x=\"%.1f\" y=\"%.1f\" class=\"topo-node-sub\">%s</text>\n",
				p.x+10, p.y+35, html.EscapeString(sub))
		}
		sb.WriteString("</g>\n")
	}

	// HCCS edges between NPU chips.
	if t := b.NPU.Topology; t != nil && t.Available && len(t.Peer) > 0 {
		for i := 0; i < len(b.NPU.Cards); i++ {
			for j := i + 1; j < len(b.NPU.Cards); j++ {
				ci, oki := centers[b.NPU.Cards[i].Index]
				cj, okj := centers[b.NPU.Cards[j].Index]
				if !oki || !okj {
					continue
				}
				fwd, okF := renderPeerAt(t.Peer, b.NPU.Cards[i].Index, b.NPU.Cards[j].Index)
				rev, okR := renderPeerAt(t.Peer, b.NPU.Cards[j].Index, b.NPU.Cards[i].Index)
				if !okF && !okR {
					continue
				}
				text := fwd
				if !okF {
					text = rev
				}
				lanes, present := renderPeerLink(fwd)
				if okR {
					if l, ok := renderPeerLink(rev); ok && (!present || l > lanes) {
						lanes = l
					}
				}
				width, opacity, dash, color := 2.0, 0.5, "", "#4cc9f0"
				switch {
				case present && lanes > 0:
					capped := lanes
					if capped > 8 {
						capped = 8
					}
					width = 1.8 + float64(capped)*0.6
					opacity = 0.75
					color = renderLinkColor(text)
				case present:
					width, opacity, color = 2.4, 0.7, renderLinkColor(text)
				default:
					width, opacity, dash, color = 1.2, 0.3, " stroke-dasharray=\"4 5\"", "#7890ae"
				}
				label := text
				if _, err := strconv.Atoi(strings.TrimSpace(text)); err == nil {
					label = "lane " + strings.TrimSpace(text)
				}
				fmt.Fprintf(&sb,
					"<line x1=\"%.1f\" y1=\"%.1f\" x2=\"%.1f\" y2=\"%.1f\" stroke=\"%s\" stroke-width=\"%.1f\" stroke-opacity=\"%.2f\"%s><title>%s ↔ %s：%s</title></line>\n",
					ci.x, ci.y, cj.x, cj.y, color, width, opacity, dash,
					html.EscapeString(renderNPULabel(b.NPU.Cards[i].Index)),
					html.EscapeString(renderNPULabel(b.NPU.Cards[j].Index)),
					html.EscapeString(label))
			}
		}
	}

	// Chips on top so their labels stay readable.
	chipClass := map[string]string{"npu": "topo-chip-npu", "rdma": "topo-chip-rdma", "nic": "topo-chip-nic"}
	for _, p := range panels {
		for _, c := range p.chips {
			cls := chipClass[c.kind]
			label := c.label
			if c.detail != "" {
				label += "  " + c.detail
			}
			fmt.Fprintf(&sb, "<g class=\"%s\"><title>%s</title>\n", cls, html.EscapeString(label))
			fmt.Fprintf(&sb, "<rect x=\"%.1f\" y=\"%.1f\" width=\"%.1f\" height=\"%.1f\" rx=\"4\"/>\n",
				c.x, c.y, p.w-20, chipH)
			fmt.Fprintf(&sb, "<text x=\"%.1f\" y=\"%.1f\" class=\"topo-chip-text\">%s</text>\n",
				c.x+7, c.y+15, html.EscapeString(renderTruncate(label, 34)))
			sb.WriteString("</g>\n")
		}
	}

	// Legend line.
	ly := svgH - 8
	fmt.Fprintf(&sb, "<text x=\"%.1f\" y=\"%.1f\" class=\"topo-legend\">%s</text>\n", margin, ly,
		html.EscapeString("蓝 = NPU ｜ 橙 = RDMA 网卡 ｜ 灰 = 普通网卡 ｜ 连线 = HCCS（颜色区分 HCCS/SIO，虚线 = npu-smi 报告无链路）"))
	sb.WriteString("</svg>\n")
	return sb.String()
}

// renderPoint is a node centre in SVG user units.
type renderPoint struct{ x, y float64 }

// renderEdgeEndpoints shortens a centre-to-centre line so it stops at the node
// ring instead of running underneath the label.
func renderEdgeEndpoints(a, b renderPoint, stopAt float64) (float64, float64, float64, float64, bool) {
	dx, dy := b.x-a.x, b.y-a.y
	length := math.Hypot(dx, dy)
	if length <= 2*stopAt {
		// Overlapping or coincident nodes: no meaningful edge to draw.
		return 0, 0, 0, 0, false
	}
	ux, uy := dx/length, dy/length
	return a.x + ux*stopAt, a.y + uy*stopAt, b.x - ux*stopAt, b.y - uy*stopAt, true
}

func renderHTMLLegend(sb *strings.Builder, b *Baseline) {
	n := len(b.NPU.Cards)
	if t := b.NPU.Topology; t != nil && t.CardCount > n {
		n = t.CardCount
	}
	fmt.Fprintf(sb, "<div class=\"figcap\">图：%d 张 NPU 卡的 HCCS 互联关系，节点位置不代表物理插槽顺序；鼠标悬停可查看每张卡的名称、健康状态，以及该条链路 npu-smi 报告的类型（HCCS / SIO / NA）。</div>\n", n)
	sb.WriteString("<div class=\"legend\">")
	sb.WriteString("<span><i></i>实线表示存在链路（颜色区分 HCCS / SIO）；npu-smi 给出 lane 数时，线越粗表示 lane 越多</span>")
	sb.WriteString("<span><i class=\"lg-dash\"></i>虚线表示 npu-smi 报告该对卡之间无链路（NA）</span>")
	sb.WriteString("</div>\n")
}

// ---------------------------------------------------------------------------
// HTML primitives
// ---------------------------------------------------------------------------

// renderHEscape escapes one line of collected text for HTML.
func renderHEscape(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return html.EscapeString(s)
}

// renderHText is renderHEscape with the unavailable marker for empty values.
func renderHText(s string) string {
	if strings.TrimSpace(s) == "" {
		return renderNA
	}
	return renderHEscape(s)
}

// renderHScalar escapes s, falling back to an already-safe literal.
func renderHScalar(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return html.EscapeString(fallback)
	}
	return renderHEscape(s)
}

func renderHTMLKV(sb *strings.Builder, key, value string) {
	fmt.Fprintf(sb, "<div class=\"kv-item\"><div class=\"kv-key\">%s</div><div class=\"kv-val\">%s</div></div>\n",
		html.EscapeString(key), renderHText(value))
}

func renderHTMLTable(sb *strings.Builder, headers []string, rows [][]string) {
	sb.WriteString("<table>\n<thead><tr>")
	for _, h := range headers {
		fmt.Fprintf(sb, "<th>%s</th>", html.EscapeString(h))
	}
	sb.WriteString("</tr></thead>\n<tbody>\n")
	for _, row := range rows {
		sb.WriteString("<tr>")
		for _, cell := range row {
			fmt.Fprintf(sb, "<td>%s</td>", renderHText(cell))
		}
		sb.WriteString("</tr>\n")
	}
	sb.WriteString("</tbody>\n</table>\n")
}

func renderHTMLNotice(sb *strings.Builder, title, body string) {
	sb.WriteString("<div class=\"notice\">\n")
	fmt.Fprintf(sb, "<div class=\"notice-title\">%s</div>\n", renderHText(title))
	fmt.Fprintf(sb, "<div class=\"notice-body\">%s</div>\n", renderHText(body))
	sb.WriteString("</div>\n")
}

func renderHTMLNoticeInfo(sb *strings.Builder, title, body string) {
	sb.WriteString("<div class=\"notice info\">\n")
	fmt.Fprintf(sb, "<div class=\"notice-title\">%s</div>\n", renderHText(title))
	fmt.Fprintf(sb, "<div class=\"notice-body\">%s</div>\n", renderHText(body))
	sb.WriteString("</div>\n")
}

// renderReasonPlain returns a trimmed reason or a Chinese fallback.
func renderReasonPlain(reason string) string {
	if strings.TrimSpace(reason) == "" {
		return "采集器未写入原因"
	}
	return strings.TrimSpace(reason)
}

func renderStr(s string) string {
	return strings.TrimSpace(s)
}

func renderFirst(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// renderIsRedacted reports whether any identifier in the document is masked, so
// the header can carry a redacted badge. RedactMAC keeps the OUI as "**" and
// RedactString prefixes "****", so both shapes count as masked.
func renderIsRedacted(b *Baseline) bool {
	for _, n := range b.Net {
		mac := strings.TrimSpace(n.MAC)
		if strings.HasPrefix(mac, "**") || strings.HasPrefix(mac, renderRedactedPrefix) {
			return true
		}
	}
	for _, d := range b.Memory.DIMMs {
		serial := strings.TrimSpace(d.Serial)
		if strings.HasPrefix(serial, renderRedactedPrefix) || isAllMasked(serial) {
			return true
		}
	}
	return false
}

// isAllMasked reports a value that is nothing but mask characters, which is how
// RedactString renders short identifiers.
func isAllMasked(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r != '*' {
			return false
		}
	}
	return true
}

// renderLaneCount extracts the lane count from a peer cell such as "4",
// "HCCS-4" or "2x". Text without any digit yields 0, which the SVG draws as a
// dashed "no link" edge.
// renderPeerLink interprets one peer-matrix cell from `npu-smi info -t topo`.
//
// npu-smi prints a link TYPE per pair ("HCCS", "SIO", "NA") on Ascend 910B, not
// a lane count; some versions print a number instead. A negative lanes value
// therefore means "link present, lane count not published" so callers can keep
// the edge solid instead of misreporting every real link as zero lanes.
func renderPeerLink(cell string) (lanes int, present bool) {
	t := strings.ToUpper(strings.TrimSpace(cell))
	switch t {
	case "", "-", "X", "NA", "N/A", "NONE":
		return 0, false
	}
	if n, err := strconv.Atoi(t); err == nil {
		return n, n > 0
	}
	return -1, true
}

// renderLinkColor colours an edge by the link type npu-smi reported.
func renderLinkColor(text string) string {
	switch strings.ToUpper(strings.TrimSpace(text)) {
	case "SIO":
		return "#ffb703"
	case "PCIE", "PCI":
		return "#b388ff"
	default:
		return "#4cc9f0"
	}
}

func renderLaneCount(s string) int {
	var digits strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
			continue
		}
		if digits.Len() > 0 {
			// The first number in the cell is the lane count.
			break
		}
	}
	if digits.Len() == 0 {
		return 0
	}
	n, err := strconv.Atoi(digits.String())
	if err != nil {
		return 0
	}
	return n
}

// renderTruncate shortens a label to at most n runes so it stays inside a node
// circle; it is rune-safe for Chinese card names.
func renderTruncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// renderHealthClass maps a health string onto a colour class.
func renderHealthClass(health string) string {
	h := strings.ToLower(health)
	switch {
	case strings.Contains(h, "healthy"), strings.Contains(health, "正常"), strings.Contains(health, "良好"):
		return "ok"
	case strings.Contains(h, "warning"), strings.Contains(h, "warn"), strings.Contains(health, "告警"), strings.Contains(health, "警告"):
		return "warn"
	case strings.Contains(h, "bad"), strings.Contains(h, "critical"), strings.Contains(h, "fail"), strings.Contains(health, "故障"), strings.Contains(health, "异常"):
		return "bad"
	default:
		return "ok"
	}
}
