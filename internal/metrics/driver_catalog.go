package metrics

import "sort"

const driverSourceName = "driver-ebpf"

// driverRequestedMetrics is the public contract requested for the driver
// layer. The catalog is also used to emit explicit unavailable status points
// when a symbol or the whole BPF object cannot be attached.
var driverRequestedMetrics = []string{
	"npu_ioctl_total",
	"npu_ioctl_latency_ns",
	"npu_svm_alloc_bytes",
	"npu_svm_free_bytes",
	"npu_svm_alloc_ops_total",
	"npu_svm_free_ops_total",
	"npu_xsmem_alloc_bytes",
	"npu_xsmem_free_bytes",
	"npu_xsmem_alloc_ops_total",
	"npu_xsmem_free_ops_total",
	"npu_xsmem_pool_alloc_bytes",
	"npu_xsmem_pool_free_bytes",
	"npu_xsmem_pool_ops_total",
	"npu_dma_map_latency_ns",
	"npu_dma_unmap_latency_ns",
	"npu_dma_map_bytes",
	"npu_dma_unmap_bytes",
	"npu_dma_map_ops_total",
	"npu_dma_unmap_ops_total",
	"npu_iova_alloc_free",
	"npu_iova_latency_ns",
	"npu_hdc_send_total",
	"npu_hdc_recv_total",
	"npu_hdc_submit_total",
	"npu_hdc_latency_ns",
	"npu_hdc_alloc_bytes",
	"npu_hdc_alloc_ops_total",
	"npu_task_submit_total",
	"npu_task_doorbell_total",
	"npu_task_wait_ns",
	"npu_task_done_total",
	"npu_mmap_bytes",
	"npu_mmap_ops_total",
	"npu_driver_dev_arg_read_ok_total",
	"npu_driver_dev_arg_read_fail_total",
	"npu_driver_dev_arg_cache_hit_total",
	"npu_driver_probe_entries_total",
	"npu_driver_probe_exits_total",
	"npu_driver_probe_counted_total",
}

// memNetSourceName is the source label for the memory/IOMMU observation
// object (internal/metrics/bpf/mem_net.bpf.c).
const memNetSourceName = "memnet-ebpf"

// memNetRequestedMetrics is the public contract for the memory/IOMMU side.
//
// Everything here was chosen from a measured bottleneck on 910B2/CANN 9.2.0:
// 91% of aclrtMemcpyAsync calls move <1KB, each one triggers an
// iommu_dma_alloc_iova, and free_iova_fast was observed at exactly 0 over
// consecutive 20s windows. The three ratio gauges and the release totals exist
// specifically so that anomaly is chartable instead of inferred.
var memNetRequestedMetrics = []string{
	// memcpy shape
	"npu_memcpy_ops_total",
	"npu_memcpy_bytes_total",
	"npu_memcpy_size_bytes",
	"npu_memcpy_small_pkg_ratio",
	// IOVA allocation
	"npu_iova_alloc_ops_total",
	"npu_iova_alloc_size_bytes",
	"npu_iova_alloc_latency_ns",
	"npu_iova_fastpath_total",
	"npu_iova_slowpath_total",
	"npu_iova_slowpath_ratio",
	"npu_iova_free_total",
	"npu_iova_leak_ratio",
	// IOVA rcache
	"npu_iova_rcache_get_total",
	"npu_iova_rcache_miss_total",
	"npu_iova_rcache_insert_total",
	"npu_iova_rcache_hit_ratio",
	// DMA map
	"npu_dma_map_page_ops_total",
	"npu_dma_map_per_memcpy",
	// HAL / ACL allocation
	"npu_hal_alloc_ops_total",
	"npu_hal_alloc_bytes_total",
	"npu_hal_alloc_size_bytes",
	"npu_hal_alloc_latency_ns",
	"npu_acl_alloc_ops_total",
	"npu_acl_alloc_fail_total",
	"npu_acl_free_ops_total",
	"npu_svm_map_bytes_total",
	// DevMM page allocation (often zero; see available notes)
	"npu_devmm_alloc_pages_total",
	"npu_devmm_alloc_huge_total",
	// probe health
	"npu_mem_probe_entries_total",
	"npu_mem_probe_dropped_total",
	"npu_mem_probe_missing_inflight_total",
	"npu_mem_observability_ok",
}

// netRequestedMetrics is the public contract for the network side.
//
// Deliberately no XDP: the data-plane NICs on the reference host are hns3,
// which reject native XDP, and the inference process produces no off-host
// traffic. These socket/stack probes are dormant until a multi-node run.
var netRequestedMetrics = []string{
	"npu_tcp_send_ops_total",
	"npu_tcp_send_bytes_total",
	"npu_tcp_send_size_bytes",
	"npu_tcp_recv_ops_total",
	"npu_tcp_retrans_total",
	"npu_tcp_loss_total",
	"npu_tcp_retrans_ratio",
	"npu_dev_xmit_ops_total",
}

// MemNetRequestedMetrics returns the stable memory/IOMMU metric catalog.
func MemNetRequestedMetrics() []string {
	out := append([]string(nil), memNetRequestedMetrics...)
	sort.Strings(out)
	return out
}

// NetRequestedMetrics returns the stable network metric catalog.
func NetRequestedMetrics() []string {
	out := append([]string(nil), netRequestedMetrics...)
	sort.Strings(out)
	return out
}

// DriverRequestedMetrics returns the stable driver-layer metric catalog. It is
// intentionally sorted for deterministic tests and reports.
func DriverRequestedMetrics() []string {
	out := append([]string(nil), driverRequestedMetrics...)
	sort.Strings(out)
	return out
}
