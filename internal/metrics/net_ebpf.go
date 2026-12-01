package metrics

// netEBPFSourceName is the source label for the network observation source
// (internal/metrics/bpf/mem_net.bpf.c, groups G_TCP_* and G_DEV_XMIT).
//
// It lives in this build-tag-free file -- not in net_ebpf_linux.go -- for the
// same reason memNetSourceName lives in driver_catalog.go: both the linux
// implementation and the non-linux stub need it, and a constant declared only
// in the non-linux stub leaves the linux build broken.
const netEBPFSourceName = "net-ebpf"
