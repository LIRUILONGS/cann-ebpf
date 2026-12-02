# High per-token ACL API call density and `EventSynchronize` stalls dominate inference latency on Ascend 910B2 (DeepSeek-V4.1 W4A8)

## Summary

On an 8×910B2 serving node running CANN 9.2.0, sustained inference keeps `requests_running`
around 30 while HBM sits at 91% and both AICore (0–20%) and AIVector (0–40%) stay largely idle.
Trace-level profiling of a 180 s controlled window shows **~290 `aclrtMemcpyAsync` calls, ~84 kernel
launches, ~154 `aclrtGetCurrentContext` calls and ~8.4 `aclrtMemsetAsync` calls per generated token**,
while `Runtime@EventSynchronize` accumulates **767 s** of thread time against a 279 s wall clock.
The busiest device pipe never exceeds 0.63. The evidence points to an implementation-level problem —
very high host-side API call density plus fine-grained synchronization — rather than a shortage of
compute, HBM bandwidth, or queueing capacity. Throughput in this window was **71.5 tok/s**.

## Environment

| Item | Value |
|---|---|
| Accelerator | 8 × Ascend 910B2, 64 GB HBM per card |
| CANN | 9.2.0 |
| Driver | 25.2.1 |
| Firmware | 7.7.0.9.220 |
| Container image | `quay.nju.edu.cn/ascend/vllm-ascend:v0.30.0rc2` |
| Model | `DeepSeek-V4.1-Flash-1017-Orinfer-A2-W4A8` (W4A8) |
| Launch flags (relevant) | `--mtp-drafts auto --max-speculative-tokens 0 --graph full --prefix-cache-mib 8192 --kv-offload-mib 262144 --max-active-requests 64` |
| Extra env | `HCCL_OP_EXPANSION_MODE=AIV` |

## Observed symptoms

- **Utilization vs. capacity contradiction** (Measured): with `requests_running ≈ 30`, HBM occupancy is
  ~91%, while AICore is 0–20%, AIVector 0–40%, and HBM bandwidth is 0–9%. Requests are in flight, yet
  neither compute nor memory bandwidth is being consumed.
- **Request shape** (Measured, all-day aggregate over 6,536 requests): prompt p50 **16,998** tokens,
  prompt p99 **220,256** tokens; completion p50 **359** tokens. The prompt:completion ratio is ≈ **48:1**,
  i.e. a strongly prefill-dominated, long-context workload.
- **Prefix cache and MTP** (Measured): prefix-cache hit rate **89.8%** (by token); MTP draft acceptance
  **71.7%**, with verification accounting for **86.8%** of total MTP time.
- **Zero-token windows** (Measured): under high concurrency (30–32), a substantial fraction of 10 s
  windows show both `prompt_tokens` and `generated_tokens` at 0 while `requests_running` stays ~30; the
  fraction drops markedly at lower concurrency (~8–13). Reported here only as the shape of the symptom;
  the share is load-dependent and not a constant.

## Measured evidence

**Method** (Measured): device-side trace profiled with `msprof --task-time=l1 --aic-mode=task-based
--aic-metrics=PipeUtilization`, taking over process launch. Load was a controlled 3-concurrency run over
a 180 s window: **274 requests, 12,967 generated tokens, 71.5 tok/s, 0 errors**. Wall clock **279 s**.
Trace: **20,052,923 events** (≈4.5 GB).

Per-token API call counts and cumulative durations:

| Event | Calls / token | Cumulative time (s) |
|---|---:|---:|
| `aclrtMemcpyAsync` | 290 | 95.7 |
| `aclrtGetCurrentContext` | 154 | 5.9 |
| `aclrtLaunchKernelWithHostArgs` | 84 | 20.1 |
| `aclrtGetFuncBySymbol` | 76 | 6.3 |
| `aclrtQueryEventStatus` | 73 | 3.1 |
| `aclrtRecordEvent` | 53 | 10.8 |
| `aclmdlRICaptureGetInfo` | 44 | 0.3 |
| `aclrtMemsetAsync` | 8.4 | 50.3 |
| `Node@launch` (graph node) | 8.8 | 40.9 |
| `hcom_allReduce_` | 3.9 | 18.2 |
| `Runtime@EventSynchronize` | 15 | **767.1** |

Note (Measured): cumulative time is summed across threads and can exceed the 279 s wall clock; it
measures how much thread time each call class consumed, not end-to-end latency.

Device-side pipe utilization in the same window (Measured):

| Metric | Value |
|---|---:|
| `aic_mte2_ratio` (L1 fill) | ≈ 0.62 |
| `aic_mac_ratio` (matrix compute) | ≈ 0.13 |
| vector-core `memory_bound` (mean) | 2.1 |
| busiest pipe | 0.63 |

## What we ruled out

| Hypothesis | Test / measured numbers | Conclusion |
|---|---|---|
| KV host offload drives the memcpy volume | `--kv-offload-mib` 262144 → 8192 (32× smaller); memcpy/token only 768.5 → 735.2 (−4.3%), throughput 55.7 → 56.4 tok/s | Ruled out — the hundreds of memcpys are not offload paging |
| MTP is idling / wasted | draft acceptance 71.7%; verification = 86.8% of MTP time | Ruled out — speculative decoding is working as intended |
| Batch too small | across 8 windows with a **23×** throughput spread, `mac` stayed 0.10–0.14 and `mte2` 0.53–0.63 | Ruled out — pipe ratios are independent of load |
| Host submission saturated | full-sample host API time totals **< 0.9 core** (of 192) | Ruled out — host does not saturate |
| Insufficient concurrency | all-day max concurrency **38** < limit 64 | Ruled out — the service is not concurrency-starved |
| Hardware faults | 8-card ECC / PCIe / HCCS errors all **0** | Ruled out |

## Suspected mechanism

- **Measured**: per-token call density is very high — ~290 memcpy, ~84 launches, ~154 context queries,
  ~8.4 memsets — and the largest single contributor to thread time is `Runtime@EventSynchronize`
  (767 s, 2.75× the 279 s wall clock). This co-occurs with all device pipes ≤ 0.63.
- **Measured (workload dependence)**: the sync symbol that actually blocks depends on the runtime path the
  workload takes. Under the 3-concurrency profiling run above, time went to
  `Runtime@EventSynchronize`. On the same service under live traffic, an independent 80 s capture saw
  **0 calls** to `rtEventSynchronize`, `rtStreamSynchronize`, `rtsEventSynchronize` and
  `rtsStreamSynchronize`, while `aclrtSynchronizeStreamWithTimeout` ran **9,671 times (≈121/s)** and
  `aclrtMemsetAsync` 5,353 times. So the mechanism (host threads blocked in a synchronisation call) holds
  in both cases, but the specific entry point is not constant — probing or attributing a single spelling
  would miss it.
- **Inferred**: the fine-grained waits are consistent with host threads blocking at
  per-stream / per-event granularity, so the device spends much of its time between kernels waiting on
  synchronization rather than on data or arithmetic. (Consistent with the measured pipe ratios; not yet
  isolated to a specific wait object.)
- **Inferred**: the ~290 memcpys per token most likely come from operator-level data preparation
  (weights / activations / masks). This rests on the measured offload A/B (32× offload reduction moved
  memcpy/token by only −4.3%), not on a per-operator breakdown.
- **Inferred**: the 50.3 s of `aclrtMemsetAsync` (2.5× the 20.1 s of kernel launch) suggests per-step
  buffer clearing that may be avoidable by buffer reuse, rather than clearing that is computationally
  required.
- **Boundary** (Measured limitation): host-side tracing only observes the ACL/Runtime **API layer**. It
  cannot see which operator implements a given memcpy/memset, nor the device-side scheduling that
  produces the gaps. Attributing calls to specific operators, or proving the gap length between kernels,
  requires device-side op-level timelines.

## Q&A for maintainers

1. Are the ~290 `aclrtMemcpyAsync` calls per token attributable to parameter / mask / metadata preparation
   around each operator? Is any of that copy avoidable by keeping tensors resident across steps?
2. Can `Runtime@EventSynchronize` (767 s cumulative, 15 per token) be coarsened or merged at stream
   granularity instead of waiting on individual events?
3. Can `aclrtMemsetAsync` (8.4 per token, 50.3 s cumulative) reuse buffers to avoid re-zeroing every step?
4. Is `aclmdlRICaptureGetInfo` at 44 calls per token a necessary cost of graph capture/reuse, or can the
   capture info be cached once per graph?
5. Why does `aclrtGetCurrentContext` need to be queried ~154 times per token — can the context be cached
   on the calling thread?

## Reproduction

Profiling was done by having `msprof` take over process launch (in-container), with a controlled load:

```bash
# msprof wrapping the service launch (task-based, op-level pipe metrics):
msprof --output=/tmp/msprof-run \
       --task-time=l1 --aic-mode=task-based \
       --ai-core=on --aic-metrics=PipeUtilization \
       --ascendcl=on --runtime-api=on \
       /opt/orinfer/bin/orinfer <original launch flags>

# load: 3 concurrent clients, 180 s window -> 274 requests / 12,967 generated tokens / 71.5 tok/s
```

Notes: stop any existing instance first (port conflict otherwise). In this environment `--export` /
`--analyze` produced no CSV; the numbers above were streamed from
`mindstudio_profiler_output/msprof_*.json`. `--storage-limit` rejects a bare number (needs a unit).

Data we can supply on request:
- raw trace slices around representative decode / prefill steps (per-API duration distributions);
- per-window pipe breakdown aligned to token throughput;
- the offload A/B run pair (`262144` vs `8192`) with per-token call counts;
- `/metrics` time series (prompt/completion tokens, `requests_running`, cache hit rate) for the profiled windows.

## 中文摘要

1. 现象：8×910B2 上 `requests_running≈30` 时常态，HBM 占用 91%，而 AICore 0–20%、AIVector 0–40%、HBM 带宽 0–9%——有请求在跑，算力与带宽都空着。
2. op 级实测（msprof，3 并发、180 秒、274 请求、12,967 tokens、71.5 tok/s、墙钟 279s、2,005 万条事件）。
3. 单 token 约 **290 次 memcpy、84 次 launch、154 次 GetCurrentContext、8.4 次 memset**（均为实测）。
4. 最大单项是 **`Runtime@EventSynchronize` 累计 767 秒**，为墙钟的 2.75 倍，说明 host 线程大量时间在等事件。
5. 设备侧最忙 pipe 仅 **0.63**（mte2≈0.62、mac≈0.13、向量核 memory_bound 2.1），没有任何 pipe 接近饱和。
6. 已排除（均有实测数字）：KV host offload（32× 缩小后 memcpy/token 仅 −4.3%）、MTP 空转、batch 过小（吞吐差 23× 时 pipe 比例不变）、host 提交饱和（<0.9 核）、并发不足（最大 38<64）、硬件错误（ECC/PCIe/HCCS 全 0）。
7. **推断**：细粒度 `EventSynchronize` 等待与"设备在 kernel 间隙空转"一致，疑为按流/按事件粒度的同步过细。
8. **推断**：数百次 memcpy 更可能来自算子级数据准备（权重/激活/掩码），依据是 offload A/B，而非逐算子分解。
9. **推断**：50.3 秒 memset 疑为每步缓冲区清零，可用缓冲区复用消减。
10. 边界：主机侧只能看到 ACL/Runtime API 层，看不到具体算子实现；算子归属与 kernel 间隙长度需设备侧 op 级时间线。
11. 请求形态：prompt p50 16,998 / p99 220,256，completion p50 359，prompt:completion≈48:1（prefill 主导，实测）。
12. 结论：瓶颈是实现层面的"调用密度 + 同步等待"，非硬件能力；文末列出可复现命令与可补充的数据项。
