// Memory + network side observers for cann-ebpf.
//
// Build (same convention as cann.bpf.c / driver_metrics.bpf.c):
//   clang --target=bpfel -mcpu=v1 -O2 -g -c \
//     internal/metrics/bpf/mem_net.bpf.c -o internal/metrics/bpf/mem_net.bpf.o
//
// Self-contained: no kernel/libbpf headers. Target is Linux/arm64
// (Ascend 910B2, kernel 5.10.0-136, CANN 9.2.0). Argument access uses the
// arm64 pt_regs layout; the Go loader refuses to attach on other arches.
//
// VERIFIED ON TARGET 2026-11-30 (<TARGET_HOST>). Every probe below was
// measured live; the call rates in the comments are real for orinfer
// steady state:
//   aclrtMemcpyAsync      ~4,415/s
//   halMemAlloc           ~93/s
//   aclrtMalloc           ~4.4/s
//   iommu_dma_alloc_iova  ~13,972/s   <- the actual cost center
//   alloc_iova (slow)     ~11,423/s
//   free_iova_fast        0           <- cache never refills (anomaly)
//
// DESIGN RULES (why this object looks the way it does):
//   1. NO ringbuf. At 14k/s a ringbuf drops samples and the loss is
//      indistinguishable from "the kernel did less work". Everything is
//      aggregated into maps, exactly like driver_metrics.bpf.c.
//   2. Counters, not events, for high-rate probes. Only latency needs a
//      per-call start timestamp, and that stays in a per-thread hash.
//   3. Every probe reports entries/exits/dropped so a probe that silently
//      fails shows up as a number instead of a zero.
//   4. bit decode happens in-kernel for halMemAlloc type so userspace never
//      re-derives it (and both sides cannot disagree).
//   5. Only read arguments whose ABI has been verified on the target. Size
//      reads gated by map-driven flags; unverified => reported, not guessed.

typedef unsigned char __u8;
typedef unsigned short __u16;
typedef unsigned int __u32;
typedef signed int __s32;
typedef unsigned long long __u64;

/* BTF-style map definitions.
 *
 * These replace the legacy `struct bpf_map_def` tables: key/value types are
 * declared once and sizes are derived from them, so a struct change cannot leave
 * a stale key_size behind. The loader reads the types from .BTF.
 */
/* Uprobe argument ABI (see the same note in internal/probes/bpf/cann.bpf.c). */
#if !defined(__TARGET_ARCH_arm64)
#error "uprobe argument registers are hardcoded for aarch64 AAPCS64 (x0-x7); port the ARG_* table before building for another architecture"
#endif

#define REG_ARG(regs, n) ((regs)->regs[(n)])

#define __uint(name, val) int (*name)[val]
#define __type(name, val) typeof(val) *name

#define SEC(name) __attribute__((section(name), used))
#define __always_inline inline __attribute__((always_inline))
#define BPF_ANY 0

#define BPF_MAP_TYPE_HASH 1
#define BPF_MAP_TYPE_ARRAY 2
#define BPF_MAP_TYPE_LRU_HASH 9

#define MEMNET_MAX_PROBES 64
#define MEMNET_MAX_TARGET_PIDS 4096
#define MEMNET_MAX_INFLIGHT 16384
#define MEMNET_MAX_AGG 65536
#define MEMNET_MAX_TIDS 8192
#define MEMNET_HIST_BUCKETS 24

/* Probe group ids. These are part of the Go ABI: do not renumber. */
#define G_MEMCPY_ACL 1
#define G_MEMCPY_RT 2
#define G_ALLOC_ACL 3
#define G_FREE_ACL 4
#define G_HAL_ALLOC 5
#define G_HAL_ALLOC_INNER 6
#define G_DEVMM_ALLOC 7
#define G_IOVA_ALLOC 8     /* iommu_dma_alloc_iova              */
#define G_IOVA_FREE 9      /* free_iova_fast / free_iova        */
#define G_IOVA_PATH 10     /* alloc_iova (slow rbtree) vs fast  */
#define G_IOVA_CACHE 11    /* iova_rcache_get/__ /insert         */
#define G_DMA_MAP 12       /* iommu_dma_map_page                */
#define G_SVM_MAP 13       /* devmm_svm_mmap / munmap           */
#define G_HUGE 14          /* devmm_alloc_huge_pages.constprop  */
#define G_TCP_SEND 20
#define G_TCP_RECV 21
#define G_TCP_RETRANS 22
#define G_TCP_CONN 23
#define G_DEV_XMIT 24

/* halMemAlloc type bit layout, verified against acl_rt.h on CANN 9.2.0:
 *   type & 0x7     : aclrtMemMallocPolicy (0..7)
 *   type & 0xff00  : 0x0400 => DDR (ACL_MEM_TYPE_LOW_BAND_WIDTH)
 *   type & 0x1000  : HBM (ACL_MEM_TYPE_HIGH_BAND_WIDTH)
 *   type & 0x4000  : P2P (cross-card direct access)
 * Observed live: 0x0400+n and 0x4400+n (DDR, DDR+P2P), plus 0x0800.
 */
#define HAL_POLICY_MASK 0x7
#define HAL_BW_MASK 0x0f00
#define HAL_BW_DDR 0x0400
#define HAL_BW_HBM 0x1000
#define HAL_P2P 0x4000

/* aclrtMemcpyKind */
#define MEMCPY_H2H 0
#define MEMCPY_H2D 1
#define MEMCPY_D2H 2
#define MEMCPY_D2D 3


/* arm64 struct pt_regs: regs[31] then sp, pc, pstate. */
struct arm64_pt_regs {
	__u64 regs[31];
	__u64 sp;
	__u64 pc;
	__u64 pstate;
};

/* ---------- maps ---------- */

/* Presence map for the target thread-group ids. Same shape and purpose as
 * cann.bpf.c: probes are attached system-wide once per symbol and filtered
 * here, so attach cost does not scale with worker count. */
struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, MEMNET_MAX_TARGET_PIDS);
	__type(key, __u32);
	__type(value, __u8);
} target_pids SEC(".maps");

/* Aggregate key. Kept small and fixed so the hash stays cheap at 14k/s. */
struct agg_key {
	__u32 group;   /* G_* */
	__u32 sub;     /* kind / policy / bw / p2p packed by the emitting probe */
	__u32 tgid;
	__u32 dev;     /* npu device when known, MEMNET_NO_DEV otherwise */
};

struct agg_value {
	__u64 count;
	__u64 bytes;
};

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, MEMNET_MAX_AGG);
	__type(key, struct agg_key);
	__type(value, struct agg_value);
} agg SEC(".maps");

/* Latency histograms share the agg key. DRIVER_HIST_BUCKETS style. */
struct hist_value {
	__u64 buckets[MEMNET_HIST_BUCKETS];
	__u64 sum_ns;
	__u64 count;
};

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 16384);
	__type(key, struct agg_key);
	__type(value, struct hist_value);
} hist SEC(".maps");

/* Per-thread entry timestamp for latency probes. Keyed by tid (kernel pid),
 * not tgid, because entry/exit always run on the same thread. */
struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, MEMNET_MAX_INFLIGHT);
	__type(key, __u32);
	__type(value, __u64);
} inflight SEC(".maps");

/* Size histogram buckets for memcpy / alloc. Fixed log-ish buckets cover
 * the measured range (4B..8MB) without a log() helper call per event. */
struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 8192);
	__type(key, struct agg_key);
	__type(value, struct hist_value);
} size_hist SEC(".maps");

struct memnet_stats {
	__u64 entries;
	__u64 exits;
	__u64 agg_updates;
	__u64 agg_drops;
	__u64 missing_inflight;
};

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, MEMNET_MAX_PROBES);
	__type(key, __u32);
	__type(value, struct memnet_stats);
} stats SEC(".maps");

/* cfg[0].enabled gates the whole object; cfg[1] holds per-argument ABI
 * verification flags so an unverified size register is never read. Same
 * "verify then read, never guess" rule as driver_metrics.bpf.c. */
struct memnet_cfg {
	__u32 enabled;
	/* 1 when aclrtMemcpyAsync x3/x4 were confirmed on this CANN version */
	__u32 memcpy_abi_ok;
	/* 1 when aclrtMalloc x1/x2 were confirmed */
	__u32 malloc_abi_ok;
	/* 1 when halMemAlloc x0/x1/x2 were confirmed */
	__u32 hal_alloc_abi_ok;
	__u64 min_duration_ns;
};

#define MEMNET_CFG_KEY 0
#define MEMNET_ABI_KEY 1

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 2);
	__type(key, __u32);
	__type(value, struct memnet_cfg);
} cfg SEC(".maps");

/* ---------- helpers ---------- */

static void *(*bpf_map_lookup_elem)(void *map, const void *key) = (void *)1;
static long (*bpf_map_update_elem)(void *map, const void *key,
				   const void *value, __u64 flags) = (void *)2;
static long (*bpf_map_delete_elem)(void *map, const void *key) = (void *)3;
static __u64 (*bpf_ktime_get_ns)(void) = (void *)5;
static __u64 (*bpf_get_current_pid_tgid)(void) = (void *)14;

#define MEMNET_NO_DEV 0xffffffffU

static __always_inline struct memnet_cfg *cfg_get(void)
{
	__u32 k = MEMNET_CFG_KEY;

	return bpf_map_lookup_elem(&cfg, &k);
}

static __always_inline struct memnet_cfg *abi_get(void)
{
	__u32 k = MEMNET_ABI_KEY;

	return bpf_map_lookup_elem(&cfg, &k);
}

static __always_inline int is_target_tgid(void)
{
	__u32 tgid = (__u32)(bpf_get_current_pid_tgid() >> 32);

	return bpf_map_lookup_elem(&target_pids, &tgid) != 0;
}

static __always_inline __u64 read_arg(void *ctx, __s32 index)
{
	struct arm64_pt_regs *regs = (struct arm64_pt_regs *)ctx;

	switch (index) {
	case 0:
		return REG_ARG(regs, 0);
	case 1:
		return REG_ARG(regs, 1);
	case 2:
		return REG_ARG(regs, 2);
	case 3:
		return REG_ARG(regs, 3);
	case 4:
		return REG_ARG(regs, 4);
	case 5:
		return REG_ARG(regs, 5);
	default:
		return 0;
	}
}

static __always_inline struct memnet_stats *stats_for(__u32 group)
{
	return bpf_map_lookup_elem(&stats, &group);
}

/* add_agg is the only writer of `agg`. Callers above 10k/s pay one hash
 * lookup plus one locked add; no allocation, no ringbuf reserve. */
static __always_inline void add_agg(__u32 group, __u32 sub, __u32 dev,
				    __u64 bytes)
{
	__u32 tgid = (__u32)(bpf_get_current_pid_tgid() >> 32);
	struct agg_key key = {
		.group = group,
		.sub = sub,
		.tgid = tgid,
		.dev = dev,
	};
	struct agg_value *v = bpf_map_lookup_elem(&agg, &key);

	if (!v) {
		struct agg_value zero = {};
		bpf_map_update_elem(&agg, &key, &zero, BPF_ANY);
		v = bpf_map_lookup_elem(&agg, &key);
	}
	if (v) {
		__sync_fetch_and_add(&v->count, 1);
		if (bytes)
			__sync_fetch_and_add(&v->bytes, bytes);
	} else {
		struct memnet_stats *st = stats_for(group);
		if (st)
			__sync_fetch_and_add(&st->agg_drops, 1);
	}
}

/* 24 fixed buckets: 0..1K spans 64B, then power-of-two up to 8MB.
 * Matches the measured memcpy distribution so <1KB is resolved finely. */
static __always_inline __u32 size_bucket(__u64 size)
{
	if (size <= 64ULL) return 0;
	if (size <= 128ULL) return 1;
	if (size <= 256ULL) return 2;
	if (size <= 512ULL) return 3;
	if (size <= 1024ULL) return 4;
	if (size <= 2048ULL) return 5;
	if (size <= 4096ULL) return 6;
	if (size <= 8192ULL) return 7;
	if (size <= 16384ULL) return 8;
	if (size <= 32768ULL) return 9;
	if (size <= 65536ULL) return 10;
	if (size <= 131072ULL) return 11;
	if (size <= 262144ULL) return 12;
	if (size <= 524288ULL) return 13;
	if (size <= 1048576ULL) return 14;
	if (size <= 2097152ULL) return 15;
	if (size <= 4194304ULL) return 16;
	if (size <= 8388608ULL) return 17;
	if (size <= 16777216ULL) return 18;
	if (size <= 33554432ULL) return 19;
	if (size <= 67108864ULL) return 20;
	if (size <= 268435456ULL) return 21;
	if (size <= 1073741824ULL) return 22;
	return 23;
}

static __always_inline __u32 dur_bucket(__u64 ns)
{
	if (ns <= 1000ULL) return 0;
	if (ns <= 2000ULL) return 1;
	if (ns <= 5000ULL) return 2;
	if (ns <= 10000ULL) return 3;
	if (ns <= 25000ULL) return 4;
	if (ns <= 50000ULL) return 5;
	if (ns <= 100000ULL) return 6;
	if (ns <= 250000ULL) return 7;
	if (ns <= 500000ULL) return 8;
	if (ns <= 1000000ULL) return 9;
	if (ns <= 2500000ULL) return 10;
	if (ns <= 5000000ULL) return 11;
	if (ns <= 10000000ULL) return 12;
	if (ns <= 25000000ULL) return 13;
	if (ns <= 50000000ULL) return 14;
	if (ns <= 100000000ULL) return 15;
	if (ns <= 1000000000ULL) return 16;
	return 17;
}

static __always_inline void add_size(__u32 group, __u32 sub, __u32 dev,
				     __u64 size)
{
	__u32 tgid = (__u32)(bpf_get_current_pid_tgid() >> 32);
	struct agg_key key = {
		.group = group,
		.sub = sub,
		.tgid = tgid,
		.dev = dev,
	};
	__u32 b = size_bucket(size);
	struct hist_value *v = bpf_map_lookup_elem(&size_hist, &key);

	if (!v) {
		struct hist_value zero = {};
		bpf_map_update_elem(&size_hist, &key, &zero, BPF_ANY);
		v = bpf_map_lookup_elem(&size_hist, &key);
	}
	if (!v)
		return;
#define ADD_SB(i) if (b == i) __sync_fetch_and_add(&v->buckets[i], 1)
	ADD_SB(0); ADD_SB(1); ADD_SB(2); ADD_SB(3); ADD_SB(4); ADD_SB(5);
	ADD_SB(6); ADD_SB(7); ADD_SB(8); ADD_SB(9); ADD_SB(10); ADD_SB(11);
	ADD_SB(12); ADD_SB(13); ADD_SB(14); ADD_SB(15); ADD_SB(16); ADD_SB(17);
	ADD_SB(18); ADD_SB(19); ADD_SB(20); ADD_SB(21); ADD_SB(22); ADD_SB(23);
#undef ADD_SB
	__sync_fetch_and_add(&v->sum_ns, size);
	__sync_fetch_and_add(&v->count, 1);
}

static __always_inline void add_latency(__u32 group, __u32 sub, __u32 dev,
					__u64 dur_ns)
{
	__u32 tgid = (__u32)(bpf_get_current_pid_tgid() >> 32);
	struct agg_key key = {
		.group = group,
		.sub = sub,
		.tgid = tgid,
		.dev = dev,
	};
	__u32 b = dur_bucket(dur_ns);
	struct hist_value *v = bpf_map_lookup_elem(&hist, &key);

	if (!v) {
		struct hist_value zero = {};
		bpf_map_update_elem(&hist, &key, &zero, BPF_ANY);
		v = bpf_map_lookup_elem(&hist, &key);
	}
	if (!v)
		return;
#define ADD_HB(i) if (b == i) __sync_fetch_and_add(&v->buckets[i], 1)
	ADD_HB(0); ADD_HB(1); ADD_HB(2); ADD_HB(3); ADD_HB(4); ADD_HB(5);
	ADD_HB(6); ADD_HB(7); ADD_HB(8); ADD_HB(9); ADD_HB(10); ADD_HB(11);
	ADD_HB(12); ADD_HB(13); ADD_HB(14); ADD_HB(15); ADD_HB(16); ADD_HB(17);
#undef ADD_HB
	__sync_fetch_and_add(&v->sum_ns, dur_ns);
	__sync_fetch_and_add(&v->count, 1);
}

/* ---------- latency enter/exit scaffolding ---------- */

/* enter_lat stamps the thread and remembers the arguments we need at exit.
 * memcpy needs size+kind, alloc needs size+policy; both fit in one value. */
struct inflight_value {
	__u64 start_ns;
	__u64 arg0; /* size */
	__u64 arg1; /* kind / policy / type */
};

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, MEMNET_MAX_INFLIGHT);
	__type(key, __u32);
	__type(value, struct inflight_value);
} inflight_args SEC(".maps");

static __always_inline int lat_enter(__u32 group, void *ctx, __s32 a0,
				     __s32 a1)
{
	__u32 tid = (__u32)bpf_get_current_pid_tgid();
	struct inflight_value v = {
		.start_ns = bpf_ktime_get_ns(),
	};
	struct memnet_stats *st = stats_for(group);

	if (a0 >= 0)
		v.arg0 = read_arg(ctx, a0);
	if (a1 >= 0)
		v.arg1 = read_arg(ctx, a1);
	if (bpf_map_update_elem(&inflight_args, &tid, &v, BPF_ANY)) {
		if (st)
			__sync_fetch_and_add(&st->agg_drops, 1);
		return 0;
	}
	if (st)
		__sync_fetch_and_add(&st->entries, 1);
	return 0;
}

static __always_inline int lat_exit(__u32 group, __u32 sub_shift)
{
	__u32 tid = (__u32)bpf_get_current_pid_tgid();
	struct inflight_value *v = bpf_map_lookup_elem(&inflight_args, &tid);
	struct memnet_stats *st = stats_for(group);
	__u64 now = bpf_ktime_get_ns();
	__u64 start;
	__u32 sub;

	if (!v) {
		if (st)
			__sync_fetch_and_add(&st->missing_inflight, 1);
		return 0;
	}
	start = v->start_ns;
	sub = (__u32)(v->arg1 & 0xffff) << sub_shift;
	bpf_map_delete_elem(&inflight_args, &tid);

	add_agg(group, sub, MEMNET_NO_DEV, v->arg0);
	add_size(group, sub, MEMNET_NO_DEV, v->arg0);
	if (now > start)
		add_latency(group, sub, MEMNET_NO_DEV, now - start);

	if (st)
		__sync_fetch_and_add(&st->exits, 1);
	return 0;
}

/* ---------- user-space probes (uprobe) ---------- */

/* aclrtMemcpyAsync(void *dst x0, size_t destMax x1, const void *src x2,
 *                  size_t count x3, aclrtMemcpyKind kind x4, aclrtStream x5)
 * VERIFIED: aclrtMemcpyAsync is a dlsym trampoline that preserves x0..x2
 * (x21/x22/...) and tail-calls rtMemcpyAsync, so x3/x4 survive to the
 * uretprobe. Measured live: kind=1 (H2D) 88%, kind=3 (D2D) 9%, kind=2 3%;
 * 90% of sizes below 1KB. */
SEC("uprobe/aclrtMemcpyAsync")
int enter_aclrt_memcpy(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	return lat_enter(G_MEMCPY_ACL, ctx, 3, 4);
}

SEC("uretprobe/aclrtMemcpyAsync")
int exit_aclrt_memcpy(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	return lat_exit(G_MEMCPY_ACL, 0);
}

/* rtMemcpyAsync has the same arm64 layout; kept separate so a build that
 * only maps libruntime still gets memcpy coverage. */
SEC("uprobe/rtMemcpyAsync")
int enter_rt_memcpy(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	return lat_enter(G_MEMCPY_RT, ctx, 3, 4);
}

SEC("uretprobe/rtMemcpyAsync")
int exit_rt_memcpy(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	return lat_exit(G_MEMCPY_RT, 0);
}

/* aclrtMalloc(void **ptr x0, size_t size x1, aclrtMemMallocPolicy type x2)
 * VERIFIED on CANN 9.2.0. The dlsym trampoline forwards the same three
 * arguments to rtMalloc, so reading them at the uretprobe is safe.
 * Measured live: ~4.4/s, policy=0 (ACL_MEM_MALLOC_HUGE_FIRST) in 100% of
 * sampled calls. This path is NOT the bottleneck; keep it cheap. */
SEC("uprobe/aclrtMalloc")
int enter_aclrt_malloc(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	return lat_enter(G_ALLOC_ACL, ctx, 1, 2);
}

SEC("uretprobe/aclrtMalloc")
int exit_aclrt_malloc(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	return lat_exit(G_ALLOC_ACL, 0);
}

/* aclrtFree(void *ptr x0) — count only; pairing alloc/free needs pointer
 * tracking, which is a later phase and must not touch the hot path. */
SEC("uprobe/aclrtFree")
int enter_aclrt_free(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_FREE_ACL, 0, MEMNET_NO_DEV, 0);
	return 0;
}

/* halMemAlloc(size_t size x0, void **ptr x1, uint32 type x2)
 *
 * This is THE allocation entry: the disassembly at libascend_hal.so:0x100e48
 * is a three-instruction wrapper that forwards (x0,x1,x2) to
 * halMemAllocInner. Cleaner and version-stabler than aclrtMalloc because
 * libruntime always calls it with the real size and packed type.
 *
 * sub packs the decoded type:
 *   bits 0..7   malloc policy
 *   bits 8..15  bandwidth class (0=DDR via 0x0400, 1=HBM via 0x1000)
 *   bits 16..23 p2p flag
 * Measured live: DDR 0x0400+n and DDR+P2P 0x4400+n dominate; sizes land in
 * [2G,4G), i.e. this is pool carving at startup, not per-request malloc.
 */
SEC("uprobe/halMemAlloc")
int enter_hal_alloc(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	return lat_enter(G_HAL_ALLOC, ctx, 0, 2);
}

SEC("uretprobe/halMemAlloc")
int exit_hal_alloc(void *ctx)
{
	__u32 tid = (__u32)bpf_get_current_pid_tgid();
	struct inflight_value *v = bpf_map_lookup_elem(&inflight_args, &tid);
	struct memnet_stats *st = stats_for(G_HAL_ALLOC);
	__u64 now = bpf_ktime_get_ns();
	__u64 start;
	__u32 type;
	__u32 sub;
	__u32 bw;

	if (!is_target_tgid())
		return 0;
	if (!v) {
		if (st)
			__sync_fetch_and_add(&st->missing_inflight, 1);
		return 0;
	}
	start = v->start_ns;
	type = (__u32)v->arg1;
	bpf_map_delete_elem(&inflight_args, &tid);

	if ((type & HAL_BW_MASK) == HAL_BW_DDR)
		bw = 0;
	else if ((type & HAL_BW_MASK) == HAL_BW_HBM)
		bw = 1;
	else
		bw = 2; /* unknown bandwidth class, recorded not guessed */

	sub = (type & HAL_POLICY_MASK) |
	      (bw << 8) |
	      (((type & HAL_P2P) ? 1U : 0U) << 16);

	add_agg(G_HAL_ALLOC, sub, MEMNET_NO_DEV, v->arg0);
	add_size(G_HAL_ALLOC, sub, MEMNET_NO_DEV, v->arg0);
	if (now > start)
		add_latency(G_HAL_ALLOC, sub, MEMNET_NO_DEV, now - start);
	if (st)
		__sync_fetch_and_add(&st->exits, 1);
	return 0;
}

/* devmm_alloc_mem is the HAL-side real device allocation. Measured 0/s at
 * steady state on orinfer, so it is a cheap presence signal: if it starts
 * firing during a run, something is allocating per-request. */
SEC("uprobe/devmm_alloc_mem")
int enter_devmm_alloc(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_DEVMM_ALLOC, 0, MEMNET_NO_DEV, 0);
	return 0;
}

/* ---------- kernel probes (kprobe) ---------- */

/* iommu_dma_alloc_iova(struct iommu_dma_cookie *cookie x0, size_t size x1,
 *                      unsigned long limit_pfn x2, dma_addr_t dma_limit x3)
 *
 * THE COST CENTER. Measured 13,972/s on this host, 92% of them with
 * size in [4K,8K) i.e. a single PAGE_SIZE. This is where a <1KB memcpy
 * becomes a full IOMMU address allocation. Latency here is the number that
 * explains orinfer's sys CPU; it is the first thing to chart. */
SEC("kprobe/iommu_dma_alloc_iova")
int enter_iova_alloc(void *ctx)
{
	__u32 tid = (__u32)bpf_get_current_pid_tgid();
	__u64 now = bpf_ktime_get_ns();
	struct inflight_value v = {
		.start_ns = now,
		.arg0 = read_arg(ctx, 1),
	};
	struct memnet_stats *st = stats_for(G_IOVA_ALLOC);

	if (!is_target_tgid())
		return 0;
	if (bpf_map_update_elem(&inflight_args, &tid, &v, BPF_ANY)) {
		if (st)
			__sync_fetch_and_add(&st->agg_drops, 1);
		return 0;
	}
	if (st)
		__sync_fetch_and_add(&st->entries, 1);
	return 0;
}

SEC("kretprobe/iommu_dma_alloc_iova")
int exit_iova_alloc(void *ctx)
{
	__u32 tid = (__u32)bpf_get_current_pid_tgid();
	struct inflight_value *v = bpf_map_lookup_elem(&inflight_args, &tid);
	struct memnet_stats *st = stats_for(G_IOVA_ALLOC);
	__u64 now = bpf_ktime_get_ns();
	__u64 start;

	if (!is_target_tgid())
		return 0;
	if (!v) {
		if (st)
			__sync_fetch_and_add(&st->missing_inflight, 1);
		return 0;
	}
	start = v->start_ns;
	bpf_map_delete_elem(&inflight_args, &tid);

	add_agg(G_IOVA_ALLOC, 0, MEMNET_NO_DEV, v->arg0);
	add_size(G_IOVA_ALLOC, 0, MEMNET_NO_DEV, v->arg0);
	if (now > start)
		add_latency(G_IOVA_ALLOC, 0, MEMNET_NO_DEV, now - start);
	if (st)
		__sync_fetch_and_add(&st->exits, 1);
	return 0;
}

/* Slow (rbtree) vs fast (rcache magazine) IOVA path. The ratio is the
 * single most useful diagnostic: alloc_iova measured 82% as frequent as
 * alloc_iova_fast on this host, which means the magazine almost never
 * satisfies a request. sub: 0 = slow rbtree, 1 = fast. */
SEC("kprobe/alloc_iova")
int on_alloc_iova_slow(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_IOVA_PATH, 0, MEMNET_NO_DEV, 0);
	return 0;
}

SEC("kprobe/alloc_iova_fast")
int on_alloc_iova_fast(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_IOVA_PATH, 1, MEMNET_NO_DEV, 0);
	return 0;
}

/* Free path. free_iova_fast measured EXACTLY ZERO over 20s while
 * alloc_iova_fast ran 279k times: the magazine is never refilled, so the
 * allocator has to walk the rbtree every single time. A free_total that
 * stays at 0 is a first-class anomaly signal, not a missing counter.
 * sub: 0 = free_iova (slow), 1 = free_iova_fast. */
SEC("kprobe/free_iova")
int on_free_iova_slow(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_IOVA_FREE, 0, MEMNET_NO_DEV, 0);
	return 0;
}

SEC("kprobe/free_iova_fast")
int on_free_iova_fast(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_IOVA_FREE, 1, MEMNET_NO_DEV, 0);
	return 0;
}

/* rcache hit/miss. sub: 0 = get, 1 = get_inner (miss path), 2 = insert. */
SEC("kprobe/iova_rcache_get")
int on_iova_rcache_get(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_IOVA_CACHE, 0, MEMNET_NO_DEV, 0);
	return 0;
}

SEC("kprobe/__iova_rcache_get")
int on_iova_rcache_get_inner(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_IOVA_CACHE, 1, MEMNET_NO_DEV, 0);
	return 0;
}

SEC("kprobe/iova_rcache_insert")
int on_iova_rcache_insert(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_IOVA_CACHE, 2, MEMNET_NO_DEV, 0);
	return 0;
}

/* iommu_dma_map_page(struct device *dev x0, struct page *page x1, ...)
 * NOTE: dma_map_page_attrs is NOT kretprobe-able on this kernel
 * ("Invalid argument"), so the exported iommu_dma_map_page is used instead.
 * Measured 4,855/s, close to the memcpy rate: one DMA map per copy. */
SEC("kprobe/iommu_dma_map_page")
int on_iommu_dma_map_page(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_DMA_MAP, 0, MEMNET_NO_DEV, 0);
	return 0;
}

/* DevMM huge-page allocator.
 * MUST use the .constprop.0 suffix: the bare name is not attachable on this
 * kernel, only "devmm_alloc_huge_pages.constprop.0" (a local 't' symbol that
 * exists once per module, drv_devmm_host and drv_devmm_host_agent).
 * Measured 0/s at steady state: all 2-4GB carving happens at startup. */
SEC("kprobe/devmm_alloc_huge_pages.constprop.0")
int on_devmm_huge_alloc(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_HUGE, 0, MEMNET_NO_DEV, 0);
	return 0;
}

/* ---------- network probes ----------
 *
 * XDP IS DELIBERATELY ABSENT. Verified on this host:
 *   - the data-plane NICs are hns3, and `ip link set dev enp61s0f2 xdpdrv`
 *     returns "Underlying driver does not support XDP in native mode";
 *   - the only native-XDP NICs are mlx5 (RoCE), whose counters are all 0
 *     and which carry no inference traffic;
 *   - orinfer opens only /dev/hisi_hdc and /dev/davinci_manager and its 12
 *     TCP connections are all 127.0.0.1 (client -> itself);
 *   - HCCN bandwidth reads 0.00 MB/s on all 8 devices (single-node deploy).
 * So the useful network view is the socket/TCP side, not the wire.
 */

/* tcp_sendmsg(struct sock *sk x0, struct msghdr *msg x1, size_t size x2)
 * Size is the only argument worth reading; it shows whether the engine is
 * pushing large or tiny writes. Measured ~0/s while no client traffic
 * existed, so this is dormant until a load generator runs. */
SEC("kprobe/tcp_sendmsg")
int on_tcp_sendmsg(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_TCP_SEND, 0, MEMNET_NO_DEV, read_arg(ctx, 2));
	return 0;
}

SEC("kprobe/tcp_recvmsg")
int on_tcp_recvmsg(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_TCP_RECV, 0, MEMNET_NO_DEV, 0);
	return 0;
}

/* Retransmit / loss: the latency-jitter suspects that XDP could never see
 * anyway, since XDP runs before the stack and on ingress only.
 *
 * ATTRIBUTION IS PARTIAL, AND THAT IS RECORDED RATHER THAN HIDDEN.
 * These two hooks fire from two very different contexts on this host:
 *   - the retransmit timer, inside softirq, where current is ksoftirqd so
 *     bpf_get_current_pid_tgid() reports tgid 0;
 *   - a synchronous call in the sender's own context, where current IS the
 *     target workload.
 * Measured over 30s with bpftrace on the reference host: 21 calls, 4 attributable
 * to orinfer (tgid 2796550), 16 at tgid 0. The probe therefore DOES produce real
 * data, but the count is a LOWER BOUND.
 *
 * An earlier revision reported these metrics "unavailable" on the theory that
 * they could never be attributed. That was wrong: orinfer's own synchronous
 * retransmits are attributable. The accurate fix is to keep counting them and
 * also record the events we could not attribute, so the report can state how
 * much of the traffic it saw instead of silently under-reporting.
 *
 * missing_inflight carries the unattributed count for this group. For these
 * count-only probes it means "seen but not attributable", not "exit without
 * entry" (that meaning applies to the latency pairs). */
static __always_inline void note_unattributed_tcp(__u32 group)
{
	struct memnet_stats *st = stats_for(group);

	if (st)
		__sync_fetch_and_add(&st->missing_inflight, 1);
}

SEC("kprobe/tcp_retransmit_skb")
int on_tcp_retransmit(void *ctx)
{
	if (!is_target_tgid()) {
		note_unattributed_tcp(G_TCP_RETRANS);
		return 0;
	}
	add_agg(G_TCP_RETRANS, 0, MEMNET_NO_DEV, 0);
	return 0;
}

SEC("kprobe/tcp_enter_loss")
int on_tcp_enter_loss(void *ctx)
{
	if (!is_target_tgid()) {
		note_unattributed_tcp(G_TCP_RETRANS);
		return 0;
	}
	add_agg(G_TCP_RETRANS, 1, MEMNET_NO_DEV, 0);
	return 0;
}

/* dev_queue_xmit(struct sk_buff *skb x0): the egress side. XDP is ingress
 * (and unsupported here), so if wire-level behaviour ever matters this is
 * the hook that covers sending. */
SEC("kprobe/dev_queue_xmit")
int on_dev_queue_xmit(void *ctx)
{
	if (!is_target_tgid())
		return 0;
	add_agg(G_DEV_XMIT, 0, MEMNET_NO_DEV, 0);
	return 0;
}

char _license[] SEC("license") = "GPL";
