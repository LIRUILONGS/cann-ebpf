# NPU 观测的关联与归因设计：从"看图"到"给结论"

- 文档状态：设计（含真机只读实测基线）
- 日期：2026-11-29
- 目标环境指纹（本轮实测）：`<TARGET_HOST>` / kernel `5.10.0-136.108.0.188.31.oe2203sp1.bclinux.aarch64` / 8×Ascend 910B2 / `npu-smi 25.2.1` / 容器 `<WORKLOAD_CONTAINER>`（CANN **9.2.0**）/ 服务进程 `orinfer`（host pid 2796550，state `Sl`）
- 硬约束遵守情况：全程未停止/重启任何服务或容器，未 kill orinfer，未写 /dev，未安装/卸载软件，未改生产配置；观测单次均 ≤15s；临时文件只在 `/tmp`（已清理，见 §9.4）。

---

## 0. 结论先行（TL;DR）

1. **本仓库已经具备"结论化"的骨架，缺的是数据而不是算法**：`internal/device/join.go` 已实现 `correlationId` 精确关联，`internal/diagnose` 已输出带 `confidence`/`evidence`/`unknowns` 的 verdict，`internal/report（旧 experiments/report-views 已删除）` 已实现 `BuildCriticalPath`/`BuildChangePoint`/`BuildRoofline`/`BuildSlackCDF`。本轮实测证明：**host 侧 100% 的 span 只有线程级身份（0 batch / 0 trace / 0 request_id）**，这决定了"单请求临界路径"当前**不可得**，只能到"步骤级推断"。
2. **关联链是"4 段精确 + 2 段推断 + 1 段缺失"**：host ACL 调用↔设备 msPTI activity 可以靠 `correlationId` 精确关联（9.2.0 头文件已确认该字段存在于 API/KERNEL/MEMCPY/MEMSET/MEMORY/HCCL/COMMUNICATION/EXTERNAL_CORRELATION/OVERHEAD 九种记录）；但 **msPTI 里没有 `batchId`/`traceId`**（头文件 grep 无命中），请求级身份只能由 `ms_service_profiler` 的 `request_id` 或 mstx 标记提供，而两者都需要重启/注入。
3. **瓶颈规则的硬瓶颈是"降频"和"访存带宽"两类数据源在本环境实际为空**：`--dcmi-ext` 直接失败（`dcmi_probe not found in PATH`），`--npu-smi-ext` **声明了 source 却产出 0 条 series**（meta 里 `sources` 含 `npu-smi-ext`，series 里没有任何 `npu_aicore_clock_mhz`/`npu_hbm_bandwidth_util_ratio`）。因此这两类规则必须**显式输出"证据不可用"，禁止降级成猜测**。
4. **能立刻用简单统计落地的**：`match_rate` 门禁 + busy% 判定、host 调度（off-CPU/futex）、HBM 压力（`hbm_used_ratio`，实测 93.07%）、sync 栅栏聚类做步骤重建、metrics 的 robust z / 变点。**需要新数据源的**：请求级身份、aicore 频率/HBM 带宽、驱动 ioctl 叠层、per-op roofline。

---

## 1. 实测基线（本轮真机只读证据）

> 下列每条都是本轮真实执行得到的输出，不是推断。命令均为只读；`attach` 为 ≤15s 探针挂载，挂载前后均校验了 orinfer 身份未变。

| # | 观测项 | 真实命令 / 位置 | 真实输出（节选） | 设计含义 |
|---|---|---|---|---|
| E1 | 主机 eBPF 可用性 | `/tmp/cann-ebpf-probe preflight` | `pass=15 warn=0 fail=0`；`PASS btf /sys/kernel/btf/vmlinux`、`PASS uprobe_events`、`PASS perf_event_paranoid 2`、`PASS cgroup v1` | host 侧探针链路就绪；**cgroup 是 v1**，cgroup v2 metrics 路径受限 |
| E2 | host span 规模与身份 | `attach --pid 2796550 --duration 15s` | `spans_buffered=5358 events=5358`；`context batches=0 active=0 requests=0 pids=[]` | 15s 产出 5358 span，但**无任何 batch/request 上下文** |
| E3 | span 层级构成 | `summary.md` §「上下文与归因覆盖」 | `batch span：0（0.00%）` / `thread 回退 span：5358` / `唯一 trace：0，唯一 request_id：0`；`level: thread 5358 100.00%` | **100% 线程级**。这是"不能把 tid 级写成 request 级"的实测依据（与 `docs/GAPS.md` §5 一致） |
| E4 | host 侧耗时分布 | `summary.md` §「按 function」 | `aclrtDestroyEvent 5120, p50 9910ns`；`aclrtCreateStream 96, p50 2,364,743ns`；`aclrtSynchronizeStreamWithTimeout 20, p50 5,760,502ns, p95 10,555,609ns` | 句柄 churn（每 15s 5120 次 destroyEvent / 96 次建流）；sync 是毫秒级真实等待 |
| E5 | 现有 verdict 形态 | `diagnose --input <run> -json` | `"verdict":"host_cpu_running","confidence":0.6,"reason":"off-CPU 占比仅 1.0%…是否 device_bound 仍需设备侧证据"` | 已有"结论+置信+证据+未知"的正确骨架；`evidence` 是 span_id 数组 |
| E6 | 同步屏障结构 | 全量 sync span 的 `start_ns` | 三簇：`10477257205878401…206041552`（8 个 tid，跨度 0.163ms）、`10477261900442843…101110247`（**仅 4 个 tid**）、`10477271125777733…126608048`（8 个 tid）；簇间隔 469.46ms / 922.54ms | 可用 sync 栅栏聚类**推断步骤边界**；同时存在**部分屏障（4/8）**，算法必须容忍缺员 |
| E7 | 容器↔host pid 映射 | `pidmap.json` | `container_id 8f8409f5…`; `pid_map {"13236":2796550}`; `tid_map` 含 26 项 | 跨命名空间关联必须走 pidmap，不能直接比 pid |
| E8 | 设备侧库与头 | 容器内 `libmspti.so` / `mspti_activity.h` | `libmspti.so -> /usr/local/Ascend/cann/tools/mspti/lib64/libmspti.so`；结构体 `msptiActivity{Api,Kernel,Hccl,Memory,Memset,Memcpy,ExternalCorrelation,Communication,Overhead,Marker}`；字段 `uint64 correlationId`、`uint32 streamId`、`uint32 deviceId` | 关联键的真实定义；**API 记录自带 `correlationId`**，这是精确 join 的前提 |
| E9 | 是否存在 batch/trace id | 容器内 `grep -rilE 'batchId\|batch_id\|traceId\|trace_id' mspti/` | 无任何文件命中 | msPTI **不提供** batch/trace 身份，需外部注入 |
| E10 | 服务层身份来源 | `ms_service_profiler`（26.0.0）源码 | `Profiler(Level.INFO).domain("Engine").res(request_id).event("httpReq")`；`span_start("batchFrameworkProcessing")`（domain `Schedule`）；存在 `mstx.py` | 存在 `request_id` 资源键与 batch 级 span，**但依赖 patcher 注入（需重启）** |
| E11 | 基础硬件指标 | `sample --npu-smi --duration 15s`（216 点） | `npu_aicore_utilization_ratio 0.32`、`npu_hbm_used_ratio 0.9307`、`npu_power_watts 122.5`、`npu_temperature_celsius 41` | HBM 已用 93.07%（free 6.93%），正好卡在 `-hbm-free-pct 5` 门槛之外 → 说明阈值敏感、需分级 |
| E12 | 扩展硬件指标（关键缺口） | `sample --npu-smi-ext` | `sources` 声明含 `npu-smi-ext`，但**无任何 `npu_aicore_clock_mhz` / `npu_hbm_bandwidth_util_ratio` series** | **降频 / 访存带宽两类规则在本环境无数据**，必须标 `unavailable` |
| E13 | DCMI 扩展（关键缺口） | `sample --dcmi-ext` | `sample: dcmi_probe not found in PATH (set CANN_DCMI_PROBE)`，整轮 fail-fast | DCMI-ext 后端在本机不可用（helper 未部署，且禁止安装） |
| E14 | HCCS 被动计数 | `sample --hccs`（56 series/指标） | `npu_hccs_tx_bytes_total` lane0：NPU-3 `65,679,308,440`、NPU-4 `77,612,531,040`、NPU-2 `19,100,334,500` → **跨卡 4.06×** | 跨卡通信不均衡是真实信号；但基线必须用"卡自身历史+角色"，不能一刀切 |
| E15 | 进程选择陷阱 | `ps -eo stat,comm \| grep orinfer` | `9 个 Z（zombie） + 1 个 Sl`，ppid 均为 1571249；`pgrep -f orinfer \| head -1` 命中 **2451916（Z）** | 按名字取 PID 会挂到僵尸 → 探针/映射静默空转。必须校验 `state != Z` 且 `rss>0` |
| E16 | 时间戳口径 | `metrics.meta.json` | `clock: {mono_start_ns:10477189999287199, wall_start_ns:1795965722452718309, offset_ns:1785488532453431110, drift_ns:470}` | 已有 mono↔wall 双时钟与 drift；跨源关联必须先统一到 mono 域 |
| E17 | 现有 join 契约 | `internal/device/join.go` | `(pid,tid)+start±TimeToleranceNS(默认100µs)` 匹配同名 API；`correlationId` 取设备区间；`clock_offset_ns` = 同名 start 差的中位数；阈值 `busy≥0.8→device_bound`、`≤0.2→launch_starvation`、`copy/comm≥0.5` | 关联与 verdict 的既有口径，本设计在其上扩展而非推翻 |
| E18 | 现有临界路径契约 | `internal/report（旧 experiments/report-views 已删除）/criticalpath.go` | 注释明确"`runlog.Span` 没有 stream/event 依赖边……**每个结果都标记 confidence=inferred**，从不声称精确临界路径" | 与本设计的能力边界判断一致，可直接落地 |

---

## 2. 关联模型

### 2.1 五层链条与每一跳的键

```
L0 请求     request_id (vLLM/Orinfer)        ← ms_service_profiler / mstx（需注入）
   │  [键缺失/推断]
L1 步骤     step/batch（一次 scheduler step）  ← sync 栅栏聚类（推断）或 batchFrameworkProcessing（需注入）
   │  [键缺失/推断]
L2 host 调用 aclrtLaunchKernel / Synchronize…  ← eBPF uprobe：(host pid, tid, function, start_ns)
   │  [推断：同 tid 时间包含；或 correlationId（需注入 collector）]
L3 驱动      ioctl(HCCL/DMA/任务提交)/门铃        ← eBPF kprobe/tracepoint：(pid, tid, 时间窗, ioctl cmd)
   │  [推断：device+stream+时间窗]
L4 设备活动  msPTI API/KERNEL/MEMCPY/HCCL        ← (device_id, stream_id, correlation_id)
   │  [统计归因，非逐 op]
L5 硬件计数  AICore/HBM/HCCS/温度/频率           ← (device_id, 时间区间)
```

### 2.2 键表（精确性必须如实标注）

| 跳 | 关联键 | 精确性 | 成立前置条件 | 置信度 | 实测依据 |
|---|---|---|---|---|---|
| L2→L4 | **`correlationId`**（uint64，同 device 内唯一） | **精确** | 目标进程内有 msPTI 订阅者（in-process collector 或 msprof 应用模式）；同 process 命名空间 | 高（>0.95，gate 见 §2.5） | E8 头文件确认 API 记录带 `correlationId`；`join.go` final7 实测 305/305=100% |
| L2→L4（无 collector 时） | `(pid,tid)` + `start±100µs` 同名 API，再取该 API 的 correlationId | **近似精确** | 线程复用率低、时钟偏移已估；API 名别名归一 | 中（0.6–0.9，取决于 match_rate 与 `api_name_mismatch`） | E17；`join.go` `pickAPI`/`estimateClockOffset` |
| L3→L4 | `device_id + stream_id + 时间窗重叠` | **推断** | ioctl 无 correlationId；stream 需从 handle 反推 | 低–中（0.3–0.6） | E8 中 L3 无 id 字段；E17 记录 `time_window_fallback=true` 时降级 |
| L2→L3 | `(pid,tid)` + ioctl 时间**包含**于 host span 窗口 | **推断** | 同 tid、嵌套调用无并发 | 中（0.5–0.7） | 结构化包含关系；需 `--driver` 叠加（E9 `driver_metrics.bpf.c` 存在但本轮未跑，需人工确认） |
| L4→L5 | `device_id + 时间区间`聚合（busy/利用率） | **仅统计** | 计数器必须差分；采样周期 ≤ 事件尺度 | 低（≤0.4），**绝不可逐 op 归因** | E11/E14 均为周期采样；`docs/GAPS.md` P2-10 |
| L0/L1→L2 | **无键**（当前） | **不可得** | 需 `request_id`/mstx 标记穿透到 ACL 调用 | 0（必须标 unavailable） | E3 实测 0 trace / 0 request_id；E9 无 batchId |
| L1（推断） | `sync 栅栏聚类`：同步调用按 `gap≤min(2ms, 1% 步周期)` 单链接聚类 | **推断** | 每步末尾各 tid 近似同时 sync；允许缺员 | 中（0.5–0.75） | E6 三簇（8/4/8 tid，簇内跨度 ≤0.83ms） |

**必须写进输出的三句话**：
- `correlationId` **只在同一 device 内唯一**（`docs/M3-DEVICE-JOIN.md` §7），跨卡不可直接合并。
- 一个 API 可能对应多个 kernel（融合/多 kernel），busy 必须用**区间并集**而非求和（`join.go: unionDuration`）。
- 无 collector 时是**时间窗 fallback**，`time_window_fallback=true` 时所有 device 侧结论置信度整体下调。

### 2.3 时钟域与偏移（关联的前置条件）

- host eBPF 用 `bpf_ktime_get_ns`（monotonic，boot 起）；msPTI 用其自身时间戳。二者必须归一。
- 已有做法：`estimateClockOffset` 取"同名 API start 差"的**中位数**，实测值域参考：`clock_offset_ns=761`（final7）与 `-18359`（另一 run）。
- metrics 侧已有 `mono_ns + wall_ns + drift_ns`（E16，drift 470ns）。
- **判据（可落地）**：每次 join 后输出 `clock_offset_ns` 与 `offset_dispersion`（差值 IQR）。若 `|offset| > 5ms` 或 `IQR > 2ms`，则**拒绝**给出精确关联结论，降级为 `inferred` 并在 `unknowns` 注明"时钟偏移不稳"。这条能挡住"看起来对上了但其实是错位窗口"的误判。

### 2.4 stream / handle 归属的真实缺口

- 设备活动有 `streamId`，但 **host span 没有**：E3 的 span 字段只有 `schema,run_id,profile,ts_ns,start_ns,end_ns,pid,tid,tgid,function,api,library,category,duration_ns,offcpu_ns,futex_ns,phase,attribution,source,confidence,verdict,span_id,seq`——**没有 stream/handle/返回值**。
- 后果：无法把 host 调用精确落到某条 stream，只能靠 correlationId 间接得到。
- **补法（需改探针，非本轮可做）**：在 `aclrtCreateStream`/`aclrtCreateStreamWithConfig` 的 **uretprobe** 上抓返回值 → `handle→stream` 映射表，写入 span 的 `stream_id` 字段。E4 显示 15s 内 96 次建流，说明该映射会高频刷新，需增量维护。

### 2.5 置信度分级（统一口径，禁止黑盒）

| 等级 | 定义 | 允许的结论措辞 | 数值区间 |
|---|---|---|---|
| `exact` | 键为唯一 ID（correlationId / 唯一 traceId）且无降级 | "是/属于" | ≥0.95 |
| `probable` | 键为 ID 但经过容差/别名/时钟对齐；或有单点反证未排除 | "很可能是" | 0.70–0.95 |
| `inferred` | 键为时间/结构推断（包含、栅栏聚类、跨流排序） | "推断为（依据…）" | 0.40–0.70 |
| `unavailable` | 必要数据源缺失/为空/失败 | "无法判定，缺 X" | 不适用（禁止给分数） |

**硬规则**：任何 device 侧结论都必须乘以门禁因子 `g = min(1, match_rate/0.95)`（复用 `deviceVerdicts` 的 `MatchRate` 思路，但当前实现是 `base*(0.5+0.5*MatchRate)`，建议改为除法式门禁以更严格）。

---

## 3. 瓶颈判定规则

### 3.1 规则统一结构（每条规则必须能算出四件事）

```
RuleID / 类别 / 主语层级(step|tid|device|request)
判据 = 指标集 M + 谓词 P + 阈值 θ + 窗口 W + 持续性 N
反证条件（falsifier）= 出现什么证据则撤销本结论
数据源可用性 = available | empty | unavailable（实测判定，非假设）
证据强度 = A/B/C/D（见 §3.4）
```

### 3.2 八类规则（R1–R8）

#### R1 排队（queuing）
- **判据**：`requests_waiting > 0` 且 `running ≥ 并发上限`，持续 `N≥3` 个采样；或 `admission_seconds` 的斜率 ≥ `p95(基线)×2`。
- **指标**：`o-orinfer_requests_waiting/running`、`o-orinfer_admission_seconds_total`（`docs/data/` 下有真实序列）。
- **阈值**：waiting 的 p95 > 0 且 **非首尾边界窗口**；`θ_running = argmax(running)`（用历史峰值而非硬编码）。
- **反证**：若 `running < 上限` 而 waiting>0 → 是**调度/patch**问题而非容量排队。
- **误判控制**：waiting 是 gauge，必须先做"窗口内中位数"而非瞬时值；排除 rollout/冷启动前 60s。
- **证据强度**：B（指标直接，但离请求级仍有 tid 级缺口）。
- **本环境可用性**：需 `--prometheus` 端点（本轮未验证端点，标 unknown）。

#### R2 host 调度（host scheduling）
- **判据**：`offcpu_ns/duration ≥ 0.5` 且 `futex_ns/duration ≥ 0.3` → 锁竞争；`offcpu≥0.5` 且 futex<0.3 → 非 futex 阻塞（驱动/调度）；`offcpu<0.2` → host 在跑（不一定慢）。
- **已实现**：`diagnose.go: buildVerdicts`，阈值 `-offcpu-ratio 0.5`、`-futex-ratio 0.3`，置信 `0.5+0.3r+0.2f`。
- **实测**：E5 得 `host_cpu_running, 0.6`（off-CPU 1.0%）——注意这**同时**说明 sync 的 5.76ms 等待是**在内核里忙等**而非被调度走，属于"CPU 空转等设备"，是真实成本但**不等于设备瓶颈**。
- **反证**：若 `proc_sched_run_delay` 同期暴涨 → 是宿主 CPU 争抢，不是设备。
- **误判控制**：`validBlockingSample` 已剔除 `offcpu>duration` 的污染样本（`diagnose.go:838`）——保留该逻辑。
- **证据强度**：A（直接观测，但只解释 host 侧）。

#### R3 驱动（driver）
- **判据**：ioctl 时间占 host span 比例 ≥ 0.3；或 `dma_iova` map/unmap 次数/秒 相对基线 ≥2×；或任务提交队列深度持续 >0。
- **指标**：`internal/metrics/driver_ebpf_linux.go`（kprobe + ioctl tracepoint；`driver_metrics.bpf.c`），需 `--driver --pid`。
- **阈值**：ioctl 占比 0.3（与 R2 同量级，可先共用）；IOVA churn 用 robust z（§5.1）而非绝对值。
- **反证**：若同一 span 内设备 activity 已占满 → 驱动耗时是结果不是原因。
- **本环境可用性**：**未验证**（本轮未跑 `--driver`，因需在 pid 上挂 kprobe，属可选叠加）。标注 `需人工确认`（见 §8）。
- **证据强度**：B。

#### R4 通信（communication）
- **判据**：`HCCL overlap/duration ≥ 0.5`（已实现 `-comm-threshold` 默认 0.5）**且** 至少一项外部证据：`hccs_retry_total`/`npu_hccs_error_total` 增量 >0、`npu_hccs_link_speed` 下降、跨卡 tx 速率不均衡、HCCL activity 时长占比高。
- **实测**：E14 lane0 tx 19.1–77.6GB（4.06×），说明"A 卡等 B 卡"可测；HCCS 56 series（8 卡 × 7 lane）覆盖完整。
- **阈值**：不均衡度 `max/min ≥ 2` 且持续 ≥3 窗口；retry/error 任何非零增量都报（硬件事件稀少，宁可灵敏度高）。
- **反证**：若某卡 tx 高是因为它是参数广播源（角色差异）→ 需按角色分组基线，否则误判。
- **证据强度**：HCCL 占比 A（若 collector 有 HCCL activity）；HCCS 计数 B（只证明链路忙，不证明是瓶颈）。

#### R5 设备计算（device compute）
- **判据**：`busy% ≥ 0.8 → device_bound`；`busy% ≤ 0.2 → launch_starvation`（已实现，`join.go`）。busy 必须是 host span 窗口内**设备区间并集**。
- **前置门禁**：`match_rate ≥ 0.95`，否则不出结论（`join.go` 已写 warning，但建议升级为**硬门禁**）。
- **实测**：本轮无 device.jsonl（`device_evidence imported=false`），故 `diagnose` **不输出任何 device verdict**——这是正确行为，设计上必须保留。
- **误判控制**：`dur ≥ slow_threshold(1ms)` 才计入；同一 correlationId 多 kernel 用并集。
- **证据强度**：A（当有 collector 数据时）。

#### R6 访存带宽（memory bandwidth）
- **判据**：roofline 判定——`算术强度 AI = flops/bytes < ridge` 且实测算力利用率低 → memory-bound。需要 **per-op `ops.jsonl`（flops/bytes 必填）**，`BuildRoofline` 已实现（`internal/report（旧 experiments/report-views 已删除）/roofline.go`）。
- **实测可用性**：`npu_hbm_bandwidth_util_ratio` **缺失**（E12）；msprof 侧有 `--aic-metrics Memory/MemoryL2/MemoryUB/L2Cache/MemoryAccess`（`msprof --help` 真实列出）。
- **结论**：**本环境不可算**，只能在维护窗口内跑 `msprof` 采集或部署 dcmi_probe 后算。严禁用 `hbm_used_ratio`（容量）冒充带宽。
- **证据强度**：D（当前）→ B（补齐 roofline 后）。

#### R7 降频（throttling）
- **判据**：`aicore_clock_mhz < 0.9 × 基线时钟` **且** `aicore_util > 0.9` **且** `temp > 85°C` 或 `power` 触顶 → 热/功耗降频；三者缺一不出结论。
- **实测可用性**：**`npu_aicore_clock_mhz` 在本环境完全缺失**（E12），`npu_aicore_clock_ratio` 同样缺失。温度 41°C、功耗 122.5W 正常（E11），不构成证据。
- **结论**：`unavailable`。这是最容易"编"的一类，必须在输出里显式写 `missing_evidence: ["npu_aicore_clock_mhz"]`。
- **证据强度**：D（当前）。

#### R8 HBM 受限（HBM capacity pressure）
- **判据**：`hbm_free_pct < θ` **且** 存在慢 memory 调用（已实现 `hbmPressureVerdict`，`-hbm-free-pct 5`）。
- **实测**：`hbm_used_ratio=0.9307` → free 6.93% **> 5%**，故规则静默——正确的保守行为；但 93% 已接近边界，建议**分级**：`free<10% → notice`、`free<5% → warning`、`free<2% → critical`。
- **辅助信号（本轮实测）**：`aclrtGetMemInfo 15 次 / rtMemGetInfoEx 8 次`（E4）——**内存探测频率突增**是分配压力的行为学旁证，可作为二阶证据。
- **反证**：若 free 低但 util 也低且无慢 memory 调用 → 是静态占位（模型权重），不是压力。注意 E11 显示 8 卡 HBM 用量**完全一致（0.93069–0.93077）**，典型的 DP 权重复制 → 静态占位，不能当瓶颈。
- **证据强度**：B。

### 3.3 误判控制（对所有规则统一）

1. **双侧证据原则**：任何 `*_bound` 结论必须 ≥2 条独立证据（例：device_bound 需 busy% 高 **且** 该 span 慢于 slow_threshold）。
2. **持续性**：跨 8 卡 × M 指标的扫描必须 `N≥3` 个连续窗口才升级，单窗口只报 `notice`。
3. **多重比较**：8 卡 × ~30 指标 ≈ 240 次检验，用 **Benjamini–Hochberg FDR (q=0.05)** 控制，而不是逐条 p<0.05。
4. **采样缺口**：若某源在窗口内 `points=0`（E12 的 npu-smi-ext、E13 的 dcmi-ext），该指标整体标 `unavailable`，**不得**当作"值正常"。
5. **量纲先行**：counter 一律先差分/求速率再判定（E14 是累计字节，直接比大小无意义）。
6. **基线漂移**：基线与被测同负载档位（同为 decode / 同为 prefill），避免拿 prefill 的带宽去比 decode。
7. **时钟健康**：`|clock_offset|>5ms` 或 `drift` 异常时禁止 exact 级结论（§2.3）。

### 3.4 证据强度 A/B/C/D → 与置信度映射

| 强度 | 含义 | 典型规则 | confidence 上限 |
|---|---|---|---|
| A | 精确键 + 直接指标 | L2→L4 correlationId + busy% | 0.95 |
| B | 精确键 + 间接指标，或推断键 + 直接指标 | R1/R8/R4(HCCS) | 0.8 |
| C | 推断键 + 间接指标 | R3、跨流排序 | 0.6 |
| D | 仅统计/相关性 | R6/R7 当前态、L4→L5 | 0.4（或 unavailable） |

---

## 4. 临界路径与并行度

### 4.1 能力边界（必须写在每个 CP 输出里）

- **单请求 CP：当前不可得。** 依据 E3（0 trace / 0 request_id）与 E9（msPTI 无 batchId）。
- 可获得的最细粒度是**步骤级（step）推断 CP**，且必须标 `confidence=inferred`（与 `BuildCriticalPath` 的既有契约一致，E18）。
- 一旦获得 `request_id`（§7 P2），才能升级为 `probable`；获得唯一 `traceId` + `parent_span_id` 才可 `exact`。

### 4.2 步骤重建：sync 栅栏聚类（本轮真实数据驱动）

算法：
1. 取所有 `aclrtSynchronizeStream*` span，按 `start_ns` 排序。
2. 单链接聚类：相邻 start 差 `≤ G` 归入同簇，`G = min(2ms, 1% × 步周期估计)`。E6 中簇内跨度为 0.163ms / 0.667ms / 0.830ms，`G=2ms` 足以聚类而不会并簇（簇间隔 469ms 远大于 G）。
3. 每簇 = 一个 step 的"末尾屏障"；簇的 `[min(start), max(end)]` = step 完成窗口。
4. **缺员处理**：E6 第二簇只有 4 个 tid（8 worker 中 4 个）→ 记 `barrier_coverage=4/8`，该 step 标 `partial`，其 CP 置信度下调一档（0.75→0.6）。
5. **步周期**：相邻簇起点差的中位数。E6 给 469.46ms 与 922.54ms（差 2×），提示存在**跳步/合并步**，需用中位数而非均值。

### 4.3 临界路径 DAG 与边类型

节点：`{host span} ∪ {KERNEL/MEMCPY/HCCL device activity}`。边：

| 边 | 含义 | 类型 | 依据 |
|---|---|---|---|
| parent→child | 父 span 包住子 span | exact（若有 trace context）/ inferred（同 tid 包含） | `linkCriticalPathParents` |
| launch→kernel | host `aclrtLaunchKernel` → kernel activity | **exact via correlationId** | E8 |
| kernel→kernel 同 stream | 同流串行 | **exact**（stream 内 FIFO） | E8 `streamId` |
| kernel→sync | sync 等待其前序流完成 | probable（correlationId 可覆盖时 exact） | E8 |
| 跨流/跨卡 | 栅栏/集合通信依赖 | **inferred** | §4.2 |

CP 计算：DAG 最长路径（`computeCriticalPathChain` 已实现）。**必须同时输出** `coverage = 匹配 host span 数 / 该 step host span 数`，coverage<0.8 时 CP 不可信。

### 4.4 空隙（bubble）分解

对单个 step 窗口 `[T0,T1]`：

```
busy(dev)  = |⋃ device_activity_intervals|            （并集，非求和）
bubble     = (T1 - T0) - busy(dev)
bubble_%   = bubble / (T1 - T0)
```

再按来源拆分（每项都要能落到证据）：

| 分量 | 定义 | 需要的数据 | 今天可得？ |
|---|---|---|---|
| `host_gap_head` | T0 → 首个 kernel 启动 | host span + correlationId | 需 collector |
| `inter_kernel_gap` | 同 step 内 kernel 之间未重叠的空隙 | device activity | 需 collector |
| `tail_sync_wait` | 最后一个 kernel 结束 → sync 返回 | device + sync span | 需 collector |
| `host_only_gap` | 无 device 数据时，host span 之间的空隙 | 仅 host span | **可以**（保守下界） |

> 注：无 collector 时只能给 `host_only_gap`，且要说明"这不是设备 bubble，只是 host 侧未发起调用的时间"。

### 4.5 并行度

- `P_eff = Σ busy(dev) / (T1-T0)`（有效并行流数；work-conserving 下界）。
- `P_ideal = 卡数 × 每卡 stream 数`。
- `DLP 效率 = busy / (T1-T0) / P_ideal`。
- **实测支撑**：E4 每 15s 96 次建流、5120 次 destroyEvent、8 个 worker tid 各 ~670 span（`diagnose` tids 列表）→ 说明存在 8 路 DP + 多 stream；`P_eff` 可算，但**建流/destroy 的 3.8ms/0.7ms 级开销本身就是可优化项**（host 侧 churn），值得单列一条规则 `handle_churn`。

---

## 5. 异常检测

### 5.1 时间序列异常（突变）
- **robust z**：`z = (x - median) / (1.4826 × MAD)`，阈值 `|z| ≥ 3.5`。
- **前置**：必须先转速率（counter→rate）、`MAD>0`（否则退化为 IQR）；样本 `n ≥ 30`（与 `BuildChangePoint` 的 `MinSamples=30` 一致）。
- **窗口**：用滑动中位数（窗口 5）抑制单点毛刺，再算 z。
- **实测校准依据**：E11 `aicore_util` 在 3 个采样点为 0 / 0.22 / 0.32，跨度极大 → **在采样过稀时 robust z 会把噪声当异常**，故强制 `n≥30` 且要求"异常点在 3 个连续窗口复现"。

### 5.2 变点（漂移）
- **直接复用** `internal/report（旧 experiments/report-views 已删除）/changepoint.go`：PELT 式惩罚最小二乘分割，MAD-of-first-differences 标准化，BIC 惩罚 `θ²·scale²·ln(n)`，最小分段长 `Window`，最小运行时长 5min。
- **判据**：检测到变点 **且** 变点前后均值差 ≥ `3×scale` **且** 变点处有外部事件（发布/流量变化）或跨卡同步出现 → 升为 `probable`；否则只作 annotation（该实现已明确"events 只做标注，不作因果"，正确）。

### 5.3 周期性消失（step 周期）
- step 周期序列来自 §4.2 的簇起点差。
- **方法**：对周期序列做 ACF 或 Lomb-Scargle（采样不规则时用后者），取主峰周期 `T*` 与峰能量 `E*`；与基线 `E0`（同负载档位近 30min）比较。
- **判据**：`E*/E0 < 0.5` 且 `|T*−T0|/T0 > 0.2` → "周期性丢失/步长漂移"。E6 已见 469ms 与 922ms 交替 → 该信号真实存在，不是空想。
- **误报控制**：至少 20 个 step 才做频谱；排除 prefill 阶段（周期本就不稳定）。

### 5.4 跨卡不一致
- **基线**：每卡用**自身历史 + 同角色对等卡**，不用全局均值。
- **判据**：`dev_i = |x_i − median(peers)| / (1.4826×MAD(peers))`，`dev_i ≥ 3.5` 且持续 3 窗口 → 报"卡 i 偏离对等组"。
- **实测校准**：
  - HBM used 8 卡几乎相同（0.93069–0.93077，极差 8e-5）→ 说明该维度跨卡基线**极稳**，任何 >0.5% 的偏离都值得报（高灵敏度、低误报）。
  - HCCS tx lane0 跨卡 19.1–77.6GB（4.06×）→ 说明通信维度**天然离散**，必须用"卡自身历史"做基线，否则天天误报。
- **误报控制**：BH-FDR（8 卡 × M 指标）；角色分组（广播源 vs 接收方）；排除刚重启/刚加载权重的卡。

---

## 6. 输出形态：结构化 verdict（拒绝黑盒打分）

### 6.1 Schema（在 `diagnose.Verdict` 上扩展，保持向后兼容）

```json
{
  "schema": "cann.rca.verdict.v1",
  "verdicts": [
    {
      "code": "device_bound",
      "category": "device_compute",
      "level": "step",
      "subject": { "step_id": "barrier-3", "device_ids": [0], "tid_span": [2796843, 2796859] },
      "window": { "start_ns": 10477271125777733, "end_ns": 10477271126608048 },
      "severity": "warning",
      "confidence": { "level": "inferred", "score": 0.62, "gate": { "match_rate": 0.98, "clock_offset_ns": 761 } },
      "reason": "该 step 内设备 activity 并集占窗口 84%，host 侧无阻塞（off-CPU 1.0%）。",
      "evidence": [
        { "kind": "metric", "name": "device_busy_pct", "value": 0.84, "threshold": 0.80, "source": "device.jsonl" },
        { "kind": "metric", "name": "proc_offcpu_ratio", "value": 0.01, "threshold": 0.50, "source": "spans.jsonl" },
        { "kind": "span", "span_id": "727d61…f908", "duration_ns": 12833781 }
      ],
      "counter_evidence": [
        "若同窗口 host off-CPU 占比 ≥ 0.5，则本结论降级为 host_blocked。",
        "若 match_rate < 0.95 或 time_window_fallback=true，则本结论作废。"
      ],
      "missing_evidence": [],
      "rules_fired": ["R5"],
      "alternatives": [
        { "code": "launch_starvation", "rejected_because": "busy_pct 0.84 远超 0.2 阈值" }
      ]
    }
  ],
  "unavailable": [
    { "capability": "throttling_detection", "missing": ["npu_aicore_clock_mhz"], "observed": "npu-smi-ext 声明 source 但 0 series" },
    { "capability": "request_level_critical_path", "missing": ["request_id", "trace_id"], "observed": "spans 100% thread 级" }
  ]
}
```

### 6.2 表达纪律（写进代码评审清单）

1. **每条结论必须有至少 1 条 `evidence`**，且 evidence 含 `value + threshold + source` 三元组；只有 span_id 不够（当前 `diagnose` 只给 span_id，需补数值）。
2. **每条结论必须有 `counter_evidence`**（反证条件）——这是"给结论"与"黑盒打分"的分水岭。
3. **缺数据必须出现在 `unavailable`**，不能因为"没报警"被误读为"正常"。
4. **禁止**对 `unavailable` 项给 `confidence.score`（防止 0.3 分被当成弱结论）。
5. **禁止**把 `thread` 级结论写成 `request` 级（`docs/GAPS.md` §5 硬约束）。
6. `severity` 与 `confidence` **正交**：高严重度+低置信度是合法输出（如"疑似降频，但无频率数据"）。

---

## 7. 实施优先级

### P0：现在就能用简单统计落地（数据已有，改动小）
| 项 | 依据 | 工作量 |
|---|---|---|
| ① `match_rate` 从 warning 升级为**硬门禁**（<0.95 不出 device verdict） | `join.go` 已有 warning 分支 | S |
| ② verdict 增加 `counter_evidence` + `evidence` 数值三元组 | `diagnose.go` Verdict 结构 | S |
| ③ HBM 压力**三级阈值**（10/5/2%）+ 静态占位反证（8 卡一致 → 非压力） | E11 实测 93.07%、8 卡一致 | S |
| ④ **sync 栅栏聚类**做 step 重建（含 4/8 缺员） | E6 真实簇 | M |
| ⑤ metrics 的 **robust z**（n≥30、转速率、持续 3 窗口） | §5.1 | S |
| ⑥ **PID 选择健壮化**（排除 Z/rss=0，校验 pidmap） | E15 实测 9 僵尸 | S |
| ⑦ `unavailable` 段落地（把 npu-smi-ext 空、dcmi-ext 失败、trace 缺失写进输出） | E12/E13/E3 | S |

### P1：需要新管线/维护窗口（数据源已有，但要跑起来）
| 项 | 依赖 | 备注 |
|---|---|---|
| ⑧ correlationId 规模验证（真实流量） | 维护窗口内注入 in-process collector | `m3/mspti_collector` 已有原型；**必须走窗口** |
| ⑨ 驱动 ioctl 叠层规则 R3 | `--driver --pid`（kprobe） | 需人工确认挂载安全性 |
| ⑩ HCCS 通信规则 R4（含角色分组基线） | `--hccs` 已有 | 阈值用卡自身历史 |
| ⑪ 变点/跨卡不一致接入 report | `changepoint.go` 已有 | 补 BH-FDR |

### P2：需要新数据源（真正的新能力）
| 项 | 需要什么 | 阻塞点 |
|---|---|---|
| ⑫ 请求级临界路径 | `request_id`（`ms_service_profiler` patcher）或 mstx 标记穿透到 ACL | **需重启/注入** |
| ⑬ 降频 R7 | `npu_aicore_clock_mhz` | 本机 npu-smi-ext 为空；需 dcmi_probe 或维护窗口 msprof |
| ⑭ 访存带宽 R6 | per-op `ops.jsonl`（flops/bytes）+ 峰值 | 需 msprof `--aic-metrics Memory*` |
| ⑮ stream 归属 | uprobe 抓 `aclrtCreateStream` 返回值 | 需改探针 + 新增 span 字段 |

---

## 8. 边界与「需人工确认」清单

- **msprof `--pid` 动态采集**：`docs/M3-FEASIBILITY.md` 记录 CANN 9.0.1 下三种变体均 `exit 139` 段错误。9.2.0 是否修复**未验证**，且在生产进程上试错有崩溃风险 → **需人工确认**，禁止在生产容器反复尝试。
- **in-process msPTI collector 注入**：需要重启 Orinfer 或改容器入口 → 违反"严禁停止/重启服务" → **需人工确认（维护窗口）**。
- **`--driver` kprobe 叠加**：本轮未执行；kprobe 挂在驱动热路径上有性能与稳定性风险 → **需人工确认**。
- **dcmi_probe 部署**：需要安装 helper → 违反"严禁安装软件包" → **需人工确认**。
- **`/dev` 与设备节点**：全程未写；`npu-smi` 仅走管理通道。
- **僵尸进程**：宿主有 9 个 `Z` 态 orinfer（ppid 1571249），说明上游 supervisor 未回收子进程。**不清理**（可能属于生产 supervisor 语义），仅作为观测风险登记。

---

## 9. 证据索引

### 9.1 仓库内既有实现（可直接复用）
- `internal/device/join.go` — correlationId 精确关联、时钟偏移中位数、`unionDuration` 并集、verdict 阈值（E17）
- `internal/diagnose/diagnose.go:301` `type Verdict`；`:856 buildVerdicts`；`:1011 hbmPressureVerdict`；`:1036 deviceVerdicts`（E5）
- `internal/report（旧 experiments/report-views 已删除）/criticalpath.go:40` `BuildCriticalPath`（confidence=inferred）；`changepoint.go:52` PELT；`roofline.go:37`；`slack.go:21`（E18）
- `docs/M3-DEVICE-JOIN.md`（join 契约）、`docs/M3-FEASIBILITY.md`（msprof 段错误）、`docs/GAPS.md` §5（"不把 tid 级写成 request 级"）

### 9.2 本轮真机命令（可复现）
```bash
# 主机侧（只读）
/tmp/cann-ebpf-probe preflight
/tmp/cann-ebpf-probe sample --npu-smi --duration 15s --out /tmp/probe-basic
/tmp/cann-ebpf-probe sample --npu-smi-ext --hccs --hccs-interval 10s --system --pid 2796550 --duration 15s --out /tmp/probe-metrics
/tmp/cann-ebpf-probe sample --dcmi-ext --duration 5s --out /tmp/x        # 预期失败：dcmi_probe not found
/tmp/cann-ebpf-probe attach --pid 2796550 --profile orinfer --profiles-dir /tmp/cann-profiles/profiles --duration 15s --blocking on --hardware on --output /tmp/run-attach
/tmp/cann-ebpf-probe diagnose --input /tmp/run-attach -json
ps -eo pid,ppid,stat,etime,rss,comm --no-headers | grep -i orinfer

# 容器侧（只读）
docker exec <WORKLOAD_CONTAINER> sh -c 'ls -l /usr/local/Ascend/ascend-toolkit/latest/bin/msprof; readlink -f /usr/local/Ascend/ascend-toolkit/latest'
docker exec <WORKLOAD_CONTAINER> sh -c 'grep -nE "correlation|streamId|batchId" /usr/local/Ascend/cann-9.2.0/aarch64-linux/include/mspti/mspti_activity.h'
docker exec <WORKLOAD_CONTAINER> sh -c 'source /usr/local/Ascend/ascend-toolkit/set_env.sh; msprof --help'
```

### 9.3 外部参考
- ACM Queue, *Distributed Latency Profiling through Critical Path Tracing*（CPT：以边级延迟归因识别关键路径，与本设计 §4.3 边类型划分同构）— https://queue.acm.org/detail.cfm?id=3526967
- USENIX ATC'22, *CRISP: Critical Path Analysis of Large-Scale Microservice Architectures*（跨服务关键路径 + 覆盖度，对应 §4.3 的 `coverage` 门禁）— https://www.usenix.org/conference/atc22/presentation/zhang-zhizhou
- OpenTelemetry, *Traces* 概念（span / span link / trace context 传播；本设计中 `traceId`+`parent_span_id` 即 exact 级关联的前提）— https://opentelemetry.io/docs/concepts/signals/traces/

### 9.4 临时文件清理
本轮写入宿主 `/tmp` 的文件：`/tmp/cann-ebpf-probe`、`/tmp/cann-profiles/`、`/tmp/probe-metrics/`、`/tmp/probe-basic/`、`/tmp/run-attach/` —— 已在收尾时删除（见交付说明）。本地仅保留本设计文档与只读辅助脚本 `scripts/_rsh.ps1`。
