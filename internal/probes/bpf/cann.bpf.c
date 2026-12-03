// Minimal self-contained CANN host-side probes.
// Build: clang --target=bpfel -mcpu=v1 -O2 -g -c this.c -o cann.bpf.o
// The target only needs the BPF instruction set (host is aarch64 LE).

typedef unsigned char __u8;
typedef unsigned int __u32;
typedef unsigned long long __u64;

/* BTF-style map definitions.
 *
 * These replace the legacy `struct bpf_map_def` tables: key/value types are
 * declared once and sizes are derived from them, so a struct change cannot leave
 * a stale key_size behind. The loader reads the types from .BTF.
 */
#define __uint(name, val) int (*name)[val]
#define __type(name, val) typeof(val) *name

#define SEC(name) __attribute__((section(name), used))
#define __always_inline inline __attribute__((always_inline))
#define BPF_ANY 0

#define BPF_MAP_TYPE_HASH 1
#define BPF_MAP_TYPE_ARRAY 2
#define BPF_MAP_TYPE_RINGBUF 27
#define MAX_FUNCTIONS 64


struct inflight_key {
	__u32 pid;
	__u32 tid;
	__u32 func_id;
	__u32 pad;
};

struct inflight_value {
	__u64 start_ns;
	/* size/kind are only filled for the memcpy-family probes; they stay 0
	 * elsewhere so an older reader sees the same shape. */
	__u64 size;
	__u32 kind;
	__u32 pad;
};

struct span_event {
	__u64 start_ns;
	__u64 dur_ns;
	__u32 pid;
	__u32 tid;
	__u32 func_id;
	__u32 flags;
	__u64 offcpu_ns;
	__u64 futex_ns;
	__u64 size;
	__u32 kind;
	__u32 pad2;
};

/* arm64 user_pt_regs: x0..x30, sp, pc, pstate. */
struct arm64_user_regs {
	__u64 regs[31];
	__u64 sp;
	__u64 pc;
	__u64 pstate;
};

#define FUNC_ACLRT_MEMCPY_ASYNC 26
#define FUNC_RT_MEMCPY_ASYNC 30

struct probe_cfg {
	__u32 enabled;
	__u32 sample_rate;
	__u64 min_duration_ns;
};

struct probe_stats {
	__u64 entries;
	__u64 exits;
	__u64 emitted;
	__u64 filtered;
	__u64 ringbuf_lost;
	__u64 missing_inflight;
	__u64 disabled;
	__u64 inflight_update_errors;
};

/* M2 host blocking attribution.
 *
 * A per-thread state entry is created by the first CANN uprobe entry for that
 * thread. sched_switch accumulates off-CPU time while the thread is inside a
 * CANN call; futex_wait kprobes accumulate futex wait time. The accumulators
 * are drained by the matching CANN uretprobe and reported per span.
 *
 * The state key is the thread id (kernel pid). Only threads that entered a
 * CANN probe get an entry, so system-wide tracepoints stay cheap and do not
 * need a separate target map.
 */
#define BLOCKING_MAX_DEPTH 64
#define SPAN_FLAG_OFFCPU 1
#define SPAN_FLAG_FUTEX 2

struct blocking_cfg {
	__u32 offcpu;
	__u32 futex;
};

/* Per-thread blocking state. Only the outermost CANN call is measured; nested
 * calls report no blocking fields (they would otherwise double count the
 * parent window). This keeps the map value layout free of variable-index
 * arrays, which the 5.10 verifier cannot always bound.
 */
struct tid_state {
	__u64 offcpu_since;
	__u64 offcpu_acc;
	__u64 futex_since;
	__u64 futex_acc;
	__u32 inflight;
	__u32 pad;
};

/* Tracepoint payloads are read through offsets supplied by the loader, not
 * through hand-written struct layouts.
 *
 * The previous version declared struct sched_switch_ctx / sched_exit_ctx /
 * futex_enter_ctx with fixed layouts taken from 5.10 aarch64. That is correct on
 * exactly one kernel: on any other kernel the fields move, the probes still load
 * and the numbers are silently wrong. Go parses
 * /sys/kernel/tracing/events/<tp>/format at start-up and fills this map, so the
 * offsets always come from the kernel that is actually running
 * (see internal/probes/kernel_layout.go).
 */
/* CO-RE for sched_switch.
 *
 * The kernel BTF on the target contains struct trace_event_raw_sched_switch, so
 * this tracepoint can be read with a CO-RE relocation instead of a runtime
 * offset: clang records the field access as "prev_pid of that type", and the
 * loader rewrites the instruction at load time if the target kernel moved it.
 *
 * The struct is declared here (rather than including a 2 MB vmlinux.h) because
 * only this one type is needed; preserve_access_index is what makes clang emit
 * the relocation. sched_process_exit and sys_enter_futex are NOT in this kernel's
 * BTF, so those two keep the runtime-offset path below.
 */
struct trace_entry_compat {
	unsigned short type;
	unsigned char flags;
	unsigned char preempt_count;
	int pid;
} __attribute__((preserve_access_index));

struct trace_event_raw_sched_switch {
	struct trace_entry_compat ent;
	char prev_comm[16];
	int prev_pid;
	int prev_prio;
	long prev_state;
	char next_comm[16];
	int next_pid;
	int next_prio;
	char __data[0];
} __attribute__((preserve_access_index));

/* Uprobe argument ABI.
 *
 * Uprobe arguments arrive in the calling convention's registers, which is user
 * ABI and therefore outside what CO-RE can describe. Keep the mapping in one
 * place and fail the build for architectures that were never verified.
 */
#if !defined(__TARGET_ARCH_arm64)
#error "uprobe argument registers are hardcoded for aarch64 AAPCS64 (x0-x7); port the ARG_* table before building for another architecture"
#endif

#define REG_ARG(regs, n) ((regs)->regs[(n)])
#define ARG_MEMCPY_SIZE 3 /* aclrtMemcpyAsync(dst, destMax, src, count, kind, stream) */
#define ARG_MEMCPY_KIND 4

struct tp_offsets {
	__u32 sched_prev_pid;
	__u32 sched_next_pid;
	__u32 sched_exit_pid;
	__u32 futex_op;
};

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, struct tp_offsets);
} tp_offsets_map SEC(".maps");


/* futex command values; FUTEX_PRIVATE_FLAG/CLOCK_REALTIME are masked off. */
#define FUTEX_CMD_MASK 0x7f
#define FUTEX_WAIT 0
#define FUTEX_WAIT_BITSET 9
#define FUTEX_WAIT_REQUEUE_PI 11


struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(max_entries, 8 * 1024 * 1024);
} events SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 65536);
	__type(key, struct inflight_key);
	__type(value, struct inflight_value);
} inflight SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, MAX_FUNCTIONS);
	__type(key, __u32);
	__type(value, struct probe_cfg);
} probe_cfg SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, MAX_FUNCTIONS);
	__type(key, __u32);
	__type(value, struct probe_stats);
} probe_stats SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, struct blocking_cfg);
} blocking_cfg SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 8192);
	__type(key, __u32);
	__type(value, struct tid_state);
} tid_state SEC(".maps");

/* Target thread-group ids. Uprobes are attached once system-wide per library
 * symbol (instead of once per target pid) and filtered here; this keeps the
 * number of perf events / teardown cost independent of the worker count.
 */
struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 4096);
	__type(key, __u32);
	__type(value, __u8);
} target_pids SEC(".maps");

static void *(*bpf_map_lookup_elem)(void *map, const void *key) = (void *)1;
static long (*bpf_map_update_elem)(void *map, const void *key,
				   const void *value, __u64 flags) = (void *)2;
static long (*bpf_map_delete_elem)(void *map, const void *key) = (void *)3;
static __u64 (*bpf_ktime_get_ns)(void) = (void *)5;
static __u32 (*bpf_get_prandom_u32)(void) = (void *)7;
static __u64 (*bpf_get_current_pid_tgid)(void) = (void *)14;
static void *(*bpf_ringbuf_reserve)(void *ringbuf, __u64 size,
				    __u64 flags) = (void *)131;
static void (*bpf_ringbuf_submit)(void *data, __u64 flags) = (void *)132;
static long (*bpf_probe_read_kernel)(void *dst, __u32 size,
				     const void *src) = (void *)113;

static __always_inline int read_tp_u32(void *ctx, __u32 off, __u32 *out)
{
	return bpf_probe_read_kernel(out, sizeof(*out), (char *)ctx + off);
}

static __always_inline struct tp_offsets *tp_offsets(void)
{
	__u32 zero = 0;
	return bpf_map_lookup_elem(&tp_offsets_map, &zero);
}

static __always_inline struct probe_stats *stats_value(__u32 func_id)
{
	return bpf_map_lookup_elem(&probe_stats, &func_id);
}

static __always_inline struct probe_cfg *cfg_value(__u32 func_id)
{
	return bpf_map_lookup_elem(&probe_cfg, &func_id);
}

static __always_inline int is_target_tgid(void)
{
	__u32 tgid = (__u32)(bpf_get_current_pid_tgid() >> 32);

	return bpf_map_lookup_elem(&target_pids, &tgid) != 0;
}

/* blocking_enter: the outermost CANN call starts a clean window. A thread is
 * running while it executes an entry, so any pending since timestamp is stale
 * (for example a tid reused after thread exit) and is dropped here.
 */
static __always_inline void blocking_enter(__u32 tid)
{
	struct tid_state initial = {};
	struct tid_state *state = bpf_map_lookup_elem(&tid_state, &tid);
	__u32 depth;

	if (!state) {
		bpf_map_update_elem(&tid_state, &tid, &initial, BPF_ANY);
		state = bpf_map_lookup_elem(&tid_state, &tid);
		if (!state)
			return;
	}
	depth = state->inflight;
	state->offcpu_since = 0;
	state->futex_since = 0;
	if (depth >= BLOCKING_MAX_DEPTH) {
		/* Missed uretprobe left the depth stuck: recover on next entry. */
		state->offcpu_acc = 0;
		state->futex_acc = 0;
		state->inflight = 1;
		return;
	}
	if (depth == 0) {
		state->offcpu_acc = 0;
		state->futex_acc = 0;
	}
	state->inflight = depth + 1;
}

/* blocking_exit drains the thread window on every exit, including calls
 * dropped by the duration/sample filter, so the depth cannot leak. Nested
 * calls report no sample: measured=false tells the caller not to set flags.
 */
static __always_inline void blocking_exit(__u32 tid, __u64 *offcpu_ns,
					  __u64 *futex_ns, __u32 *measured)
{
	struct tid_state *state = bpf_map_lookup_elem(&tid_state, &tid);
	__u32 depth;

	*offcpu_ns = 0;
	*futex_ns = 0;
	*measured = 0;
	if (!state)
		return;
	depth = state->inflight;
	if (depth == 0)
		return;
	depth--;
	state->inflight = depth;
	if (depth != 0)
		return;
	*measured = 1;
	*offcpu_ns = state->offcpu_acc;
	*futex_ns = state->futex_acc;
	state->offcpu_acc = 0;
	state->futex_acc = 0;
}

static __always_inline int on_entry(__u32 func_id, void *ctx)
{
	__u64 pid_tgid = bpf_get_current_pid_tgid();
	if (!is_target_tgid())
		return 0;
	struct inflight_key key = {
		.pid = (__u32)(pid_tgid >> 32),
		.tid = (__u32)pid_tgid,
		.func_id = func_id,
	};
	struct inflight_value value = {};
	/* aclrtMemcpyAsync(void *dst, size_t destMax, const void *src,
	 *                  size_t count, aclrtMemcpyKind kind, aclrtStream s)
	 * => x3 = count, x4 = kind. rtMemcpyAsync uses the same arm64 layout.
	 * Both were verified against the disassembly/ABI of CANN 9.2.0; the size
	 * is reported as-is and never inferred.
	 */
	if (func_id == FUNC_ACLRT_MEMCPY_ASYNC || func_id == FUNC_RT_MEMCPY_ASYNC) {
		struct arm64_user_regs *regs = (struct arm64_user_regs *)ctx;
		/* aarch64 user ABI: x3 = count, x4 = kind. This is not a kernel struct,
		 * so CO-RE cannot relocate it; the slots are named in one place and the
		 * build fails on another architecture instead of reading the wrong
		 * register.
		 */
		value.size = REG_ARG(regs, ARG_MEMCPY_SIZE);
		value.kind = (__u32)REG_ARG(regs, ARG_MEMCPY_KIND);
	}
	struct probe_stats *stats = stats_value(func_id);
	struct probe_cfg *cfg = cfg_value(func_id);

	if (!cfg || !cfg->enabled) {
		if (stats)
			stats->disabled++;
		return 0;
	}

	value.start_ns = bpf_ktime_get_ns();

	if (bpf_map_update_elem(&inflight, &key, &value, BPF_ANY)) {
		if (stats)
			stats->inflight_update_errors++;
		return 0;
	}
	blocking_enter(key.tid);
	if (stats)
		stats->entries++;
	return 0;
}

static __always_inline int on_exit(__u32 func_id)
{
	__u64 pid_tgid = bpf_get_current_pid_tgid();
	if (!is_target_tgid())
		return 0;
	struct inflight_key key = {
		.pid = (__u32)(pid_tgid >> 32),
		.tid = (__u32)pid_tgid,
		.func_id = func_id,
	};
	struct probe_stats *stats = stats_value(func_id);
	struct probe_cfg *cfg = cfg_value(func_id);
	__u64 offcpu_ns = 0;
	__u64 futex_ns = 0;
	__u32 measured = 0;


	/* Drain the thread's blocking window on every exit, even when the
	 * per-function inflight key is missing (overwritten or already deleted),
	 * so the nesting depth cannot leak and later spans cannot report a
	 * cumulative value from earlier calls.
	 */
	/* Drain unconditionally. The enable flag decides whether a sample is
	 * reported, not whether the thread's inflight depth is maintained: if a
	 * function is switched off mid-run, skipping the drain leaves depth>0, the
	 * next enter only increments it, and this thread's off-CPU attribution
	 * stays wrong until it nests 64 deep or exits.
	 */
	blocking_exit(key.tid, &offcpu_ns, &futex_ns, &measured);

	struct inflight_value *value = bpf_map_lookup_elem(&inflight, &key);

	if (!value) {
		if (stats)
			stats->missing_inflight++;
		return 0;
	}

	__u64 now = bpf_ktime_get_ns();
	__u64 start = value->start_ns;
	/* Read every field we still need into locals BEFORE deleting. RCU keeps the
	 * memory alive until this program returns, so the current code happens to
	 * work, but relying on that is avoiding the point: after delete the pointer
	 * is not something to dereference, and a future verifier or map change could
	 * reject it.
	 */
	__u64 copy_size = value->size;
	__u32 copy_kind = value->kind;
	bpf_map_delete_elem(&inflight, &key);

	if (stats)
		stats->exits++;

	if (!cfg || !cfg->enabled) {
		if (stats)
			stats->disabled++;
		return 0;
	}

	__u64 dur = now > start ? now - start : 0;
	if (dur < cfg->min_duration_ns ||
	    (cfg->sample_rate > 1 &&
	     (bpf_get_prandom_u32() % cfg->sample_rate) != 0)) {
		if (stats)
			stats->filtered++;
		return 0;
	}

	struct span_event *event =
		bpf_ringbuf_reserve(&events, sizeof(struct span_event), 0);
	if (!event) {
		if (stats)
			stats->ringbuf_lost++;
		return 0;
	}
	__u32 cfg_key = 0;
	struct blocking_cfg *bcfg = bpf_map_lookup_elem(&blocking_cfg, &cfg_key);
	event->start_ns = start;
	event->dur_ns = dur;
	event->pid = key.pid;
	event->tid = key.tid;
	event->func_id = func_id;
	event->flags = 0;
	if (bcfg && measured) {
		if (bcfg->offcpu)
			event->flags |= SPAN_FLAG_OFFCPU;
		if (bcfg->futex)
			event->flags |= SPAN_FLAG_FUTEX;
	}
	event->offcpu_ns = offcpu_ns;
	event->futex_ns = futex_ns;
	event->size = copy_size;
	event->kind = copy_kind;
	bpf_ringbuf_submit(event, 0);

	if (stats)
		stats->emitted++;
	return 0;
}

/* sched_switch fires for every context switch on the machine. It only keeps
 * bookkeeping for threads that already own a tid_state entry, so no target map
 * is needed and unrelated threads cost one hash lookup.
 */
SEC("tracepoint/sched/sched_switch")
int on_sched_switch(struct trace_event_raw_sched_switch *ctx)
{
	__u64 now = bpf_ktime_get_ns();
	/* CO-RE: the offsets come from the target kernel's BTF, not from this file. */
	__u32 prev = 0, next = 0;
	if (bpf_probe_read_kernel(&prev, sizeof(prev),
				  __builtin_preserve_access_index(&ctx->prev_pid)))
		return 0;
	if (bpf_probe_read_kernel(&next, sizeof(next),
				  __builtin_preserve_access_index(&ctx->next_pid)))
		return 0;
	struct tid_state *state;

	state = bpf_map_lookup_elem(&tid_state, &prev);
	if (state)
		state->offcpu_since = now;

	state = bpf_map_lookup_elem(&tid_state, &next);
	if (state && state->offcpu_since) {
		__u64 since = state->offcpu_since;
		state->offcpu_since = 0;
		if (state->inflight && now > since)
			state->offcpu_acc += now - since;
	}
	return 0;
}

/* Drop the per-thread state when the task exits. Without this, a reused tid
 * would inherit inflight/accumulators from a dead thread.
 */
SEC("tracepoint/sched/sched_process_exit")
int on_sched_exit(void *ctx)
{
	struct tp_offsets *offs = tp_offsets();
	if (!offs)
		return 0;
	__u32 tid = 0;
	if (read_tp_u32(ctx, offs->sched_exit_pid, &tid))
		return 0;

	bpf_map_delete_elem(&tid_state, &tid);
	return 0;
}

/* Futex waits are captured at the syscall tracepoint rather than a kprobe on
 * futex_wait: the kernel may inline or clone futex_wait at individual call
 * sites, which made a symbol-based kprobe miss most waits. The syscall
 * tracepoint fires for every futex call, so filtering by the op field gives
 * complete coverage. FUTEX_WAIT / WAIT_BITSET / WAIT_REQUEUE_PI all block.
 */
SEC("tracepoint/syscalls/sys_enter_futex")
int on_futex_enter(void *ctx)
{
	struct tp_offsets *offs = tp_offsets();
	if (!offs)
		return 0;
	__u32 op = 0;
	if (read_tp_u32(ctx, offs->futex_op, &op))
		return 0;
	__u32 cmd = op & FUTEX_CMD_MASK;
	__u32 tid;
	struct tid_state *state;

	if (cmd != FUTEX_WAIT && cmd != FUTEX_WAIT_BITSET &&
	    cmd != FUTEX_WAIT_REQUEUE_PI)
		return 0;
	tid = (__u32)bpf_get_current_pid_tgid();
	state = bpf_map_lookup_elem(&tid_state, &tid);
	if (state && state->inflight && !state->futex_since)
		state->futex_since = bpf_ktime_get_ns();
	return 0;
}

SEC("tracepoint/syscalls/sys_exit_futex")
int on_futex_exit(void *ctx)
{
	__u32 tid = (__u32)bpf_get_current_pid_tgid();
	struct tid_state *state = bpf_map_lookup_elem(&tid_state, &tid);

	if (state && state->futex_since) {
		__u64 now = bpf_ktime_get_ns();
		__u64 since = state->futex_since;
		state->futex_since = 0;
		if (state->inflight && now > since)
			state->futex_acc += now - since;
	}
	return 0;
}

#define CANN_PROBE(id, name)                                                    \
	SEC("uprobe/enter_" #name)                                               \
	int enter_##name(void *ctx) { return on_entry(id, ctx); }                 \
	SEC("uretprobe/exit_" #name)                                             \
	int exit_##name(void *ctx) { return on_exit(id); }

CANN_PROBE(1, aclrtSynchronizeStream)
CANN_PROBE(2, aclrtSynchronizeStreamWithTimeout)
CANN_PROBE(3, aclrtSynchronizeEvent)
CANN_PROBE(4, aclrtRecordEvent)
CANN_PROBE(5, aclrtStreamWaitEvent)
CANN_PROBE(6, aclrtQueryEventStatus)
CANN_PROBE(7, aclrtQueryEventWaitStatus)
CANN_PROBE(8, aclrtQueryEvent)
CANN_PROBE(9, aclrtSetDevice)
CANN_PROBE(10, aclrtGetDevice)
CANN_PROBE(11, aclrtSetCurrentContext)
CANN_PROBE(12, aclrtCreateStream)
CANN_PROBE(13, aclrtDestroyStream)
CANN_PROBE(14, aclrtCreateEvent)
CANN_PROBE(15, aclrtCreateEventWithFlag)
CANN_PROBE(16, aclrtResetEvent)
CANN_PROBE(17, aclrtDestroyEvent)
CANN_PROBE(18, aclrtMalloc)
CANN_PROBE(19, aclrtFree)
CANN_PROBE(20, aclrtMallocHost)
CANN_PROBE(21, aclrtFreeHost)
CANN_PROBE(22, aclrtHostRegister)
CANN_PROBE(23, aclrtHostUnregister)
CANN_PROBE(24, aclrtGetMemInfo)
CANN_PROBE(25, rtMemGetInfoEx)
CANN_PROBE(26, aclrtMemcpyAsync)
CANN_PROBE(27, aclrtLaunchKernel)
CANN_PROBE(28, rtKernelLaunch)
CANN_PROBE(29, rtKernelLaunchWithFlagV2)
CANN_PROBE(30, rtMemcpyAsync)
CANN_PROBE(31, HcclAllReduce)
CANN_PROBE(32, HcclAlltoAll)
CANN_PROBE(33, HcclAllGather)
CANN_PROBE(34, HcclReduceScatter)
CANN_PROBE(35, HcclBroadcast)
CANN_PROBE(36, HcclSend)
CANN_PROBE(37, HcclRecv)
CANN_PROBE(38, aclrtLaunchKernelWithHostArgs)
CANN_PROBE(39, rtsLaunchKernelWithHostArgs)
CANN_PROBE(40, aclmdlRIExecuteAsync)
CANN_PROBE(41, rtModelExecute)
// Runtime-layer wait and memset hotspots seen in Orinfer's per-token trace.
// rtEventSynchronize/rtStreamSynchronize live in libruntime.so; aclrtMemsetAsync
// is exported by libacl_rt.so and re-exported by libascendcl.so.
CANN_PROBE(42, rtEventSynchronize)
CANN_PROBE(43, rtStreamSynchronize)
CANN_PROBE(44, aclrtMemsetAsync)
CANN_PROBE(45, rtsEventSynchronize)
CANN_PROBE(46, rtsStreamSynchronize)

char _license[] SEC("license") = "GPL";
