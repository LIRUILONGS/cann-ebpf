// Package baseline collects a static hardware/software inventory of one machine.
//
// It answers "what is this machine", as opposed to the report package which
// answers "what happened during this run". Collection is read-only: it reads
// procfs/sysfs and optionally runs read-only external tools (npu-smi, lspci,
// ethtool, dmidecode). Anything that cannot be determined is reported as
// unavailable with a reason; no field is ever filled with a fabricated default.
package baseline

const SchemaV1 = "cann.baseline.v1"

// Baseline is the whole inventory document. Every section carries its own
// provenance so a reader can tell a measured value from an inferred one.
type Baseline struct {
	Schema      string        `json:"schema"`
	GeneratedAt string        `json:"generated_at"`
	ToolVersion string        `json:"tool_version"`
	Host        HostInfo      `json:"host"`
	CPU         CPUInfo       `json:"cpu"`
	Memory      MemoryInfo    `json:"memory"`
	PCI         []PCIDevice   `json:"pci"`
	Net         []NetIf       `json:"net"`
	Disk        []DiskDevice  `json:"disk"`
	NPU         NPUInfo       `json:"npu"`
	CANN        CANNInfo      `json:"cann"`
	Unavailable []Unavailable `json:"unavailable,omitempty"`
	Warnings    []string      `json:"warnings,omitempty"`
}

// Unavailable records one field or section that could not be collected. The
// reason is user-facing: it explains what was missing, never just "error".
type Unavailable struct {
	Section string `json:"section"`
	Field   string `json:"field,omitempty"`
	Reason  string `json:"reason"`
}

// HostInfo is the operating environment.
type HostInfo struct {
	Hostname      string `json:"hostname,omitempty"`
	OSName        string `json:"os_name,omitempty"`
	OSVersion     string `json:"os_version,omitempty"`
	Kernel        string `json:"kernel,omitempty"`
	Arch          string `json:"arch,omitempty"`
	UptimeSeconds uint64 `json:"uptime_seconds,omitempty"`
	BootTime      string `json:"boot_time,omitempty"`
	// DMI identity: on bare-metal arm64 servers this is often the only place
	// the machine model is written down (cpuinfo carries no model name).
	SystemVendor string `json:"system_vendor,omitempty"`
	SystemModel  string `json:"system_model,omitempty"`
	BoardName    string `json:"board_name,omitempty"`
	BIOSVersion  string `json:"bios_version,omitempty"`
	Source       string `json:"source,omitempty"`
}

// CPUInfo describes processors and their NUMA placement.
type CPUInfo struct {
	Model      string         `json:"model,omitempty"`
	Vendor     string         `json:"vendor,omitempty"`
	Sockets    int            `json:"sockets,omitempty"`
	Cores      int            `json:"cores,omitempty"`
	Threads    int            `json:"threads,omitempty"`
	MaxFreqMHz int            `json:"max_freq_mhz,omitempty"`
	MinFreqMHz int            `json:"min_freq_mhz,omitempty"`
	CurFreqMHz int            `json:"cur_freq_mhz,omitempty"`
	CacheKB    map[string]int `json:"cache_kb,omitempty"`
	NUMA       []NUMANode     `json:"numa,omitempty"`
	Source     string         `json:"source,omitempty"`
}

// NUMANode is one NUMA node with its CPU list and memory size.
type NUMANode struct {
	ID         int    `json:"id"`
	CPUs       string `json:"cpus,omitempty"`
	MemTotalKB uint64 `json:"mem_total_kb,omitempty"`
	MemFreeKB  uint64 `json:"mem_free_kb,omitempty"`
}

// MemoryInfo is host memory.
type MemoryInfo struct {
	TotalKB     uint64 `json:"total_kb"`
	FreeKB      uint64 `json:"free_kb"`
	AvailableKB uint64 `json:"available_kb"`
	SwapTotalKB uint64 `json:"swap_total_kb"`
	SwapFreeKB  uint64 `json:"swap_free_kb"`
	DIMMs       []DIMM `json:"dimms,omitempty"`
	Source      string `json:"source,omitempty"`
}

// DIMM is one memory module reported by dmidecode. Only populated when the
// caller allowed dmidecode and it was readable (root, not a container).
type DIMM struct {
	Locator  string `json:"locator,omitempty"`
	SizeMB   uint64 `json:"size_mb,omitempty"`
	Type     string `json:"type,omitempty"`
	SpeedMTs int    `json:"speed_mts,omitempty"`
	Rank     string `json:"rank,omitempty"`
	// Serial is redacted unless redaction is disabled.
	Serial string `json:"serial,omitempty"`
}

// PCIDevice is one PCI function.
type PCIDevice struct {
	Slot      string `json:"slot"`
	VendorID  string `json:"vendor_id"`
	DeviceID  string `json:"device_id"`
	Class     string `json:"class,omitempty"`
	Driver    string `json:"driver,omitempty"`
	LinkSpeed string `json:"link_speed,omitempty"`
	LinkWidth string `json:"link_width,omitempty"`
	NUMANode  *int   `json:"numa_node,omitempty"`
	IsNPU     bool   `json:"is_npu,omitempty"`
	IsNet     bool   `json:"is_net,omitempty"`
	IsStorage bool   `json:"is_storage,omitempty"`
}

// NetIf is one network interface.
type NetIf struct {
	Name       string `json:"name"`
	MAC        string `json:"mac,omitempty"` // redacted unless disabled
	Driver     string `json:"driver,omitempty"`
	SpeedMbps  int64  `json:"speed_mbps,omitempty"`
	Duplex     string `json:"duplex,omitempty"`
	MTU        int    `json:"mtu,omitempty"`
	OperState  string `json:"oper_state,omitempty"`
	NUMANode   *int   `json:"numa_node,omitempty"`
	PCISlot    string `json:"pci_slot,omitempty"`
	IsRDMA     bool   `json:"is_rdma,omitempty"`
	RDMADevice string `json:"rdma_device,omitempty"`
	Source     string `json:"source,omitempty"`
}

// DiskDevice is one block device.
type DiskDevice struct {
	Name       string   `json:"name"`
	Model      string   `json:"model,omitempty"`
	SizeGB     float64  `json:"size_gb,omitempty"`
	Rotational bool     `json:"rotational"`
	Mounts     []string `json:"mounts,omitempty"`
}

// NPUInfo lists NPU cards and the interconnect topology.
type NPUInfo struct {
	Available     bool          `json:"available"`
	Reason        string        `json:"reason,omitempty"`
	Tool          string        `json:"tool,omitempty"` // npu-smi | dcmi_probe
	ToolVersion   string        `json:"tool_version,omitempty"`
	DriverVersion string        `json:"driver_version,omitempty"`
	Cards         []NPUCard     `json:"cards,omitempty"`
	Topology      *HCCSTopology `json:"topology,omitempty"`
	Source        string        `json:"source,omitempty"`
}

// NPUCard is one NPU die as reported by npu-smi board info.
type NPUCard struct {
	Index       int    `json:"index"`
	Name        string `json:"name,omitempty"`
	Health      string `json:"health,omitempty"`
	BusID       string `json:"bus_id,omitempty"`
	BoardID     string `json:"board_id,omitempty"`
	FirmwareVer string `json:"firmware_ver,omitempty"`
	HBMUsedMB   uint64 `json:"hbm_used_mb,omitempty"`
	HBMTotalMB  uint64 `json:"hbm_total_mb,omitempty"`
	ChipCount   int    `json:"chip_count,omitempty"`
	NUMANode    *int   `json:"numa_node,omitempty"`
}

// HCCSTopology is the card-to-card link layout. Peer[i][j] is the lane text
// from card i to card j, normalised from npu-smi's table.
type HCCSTopology struct {
	Available bool       `json:"available"`
	Reason    string     `json:"reason,omitempty"`
	CardCount int        `json:"card_count,omitempty"`
	Peer      [][]string `json:"peer,omitempty"`
	LinkSpeed []int      `json:"link_speed,omitempty"`
	LaneMode  []int      `json:"lane_mode,omitempty"`
	Source    string     `json:"source,omitempty"`
}

// CANNInfo is the Ascend software stack version.
type CANNInfo struct {
	ToolkitVersion  string `json:"toolkit_version,omitempty"`
	DriverVersion   string `json:"driver_version,omitempty"`
	FirmwareVersion string `json:"firmware_version,omitempty"`
	AscendHome      string `json:"ascend_home,omitempty"`
	VersionFile     string `json:"version_file,omitempty"`
	Source          string `json:"source,omitempty"`
}

// NUMAOf returns a pointer to a known NUMA node id. Node 0 is a real node, so
// the JSON field is a pointer: nil means "unknown", 0 means "node zero".
func NUMAOf(n int) *int { return &n }
