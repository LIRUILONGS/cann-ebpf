# 命令参考

本文件由 `scripts/gen-commands.py` 从二进制自身的 `-h` 输出生成，参数以代码为准。
重新生成：先导出每个子命令的 help 到 `.analysis/flags.json`，再 `python3 scripts/gen-commands.py`。日期：2026-12-02。

通用约定：

- 所有命令都支持 `-h` 查看参数；`--json` 为机器可读输出（若该命令有）。
- 采集类命令写到 `--out` 指定的目录，目录里是 `spans.jsonl` / `metrics.jsonl` / `manifest.json` 等契约文件。
- `report` 是只读的：它只读契约文件，不会重新挂探针。

验证：2026-12-02 在 <TARGET_HOST>（8×910B2 / openEuler aarch64）上逐个执行过。
17 个用真实数据跑通；`ops` 用 msprof 格式的合成 trace 验证（该机未装 CANN toolkit，无真实 trace）。

## 总览

按工作流分五组：确认机器 → 查环境 → 采数据 → 一条龙 → 深入分析。

**一、机器与版本** — 先确认机器是什么、工具是什么版本

| 命令 | 用途 | 何时用 |
|---|---|---|
| [`baseline`](#baseline) | 扫机器静态清单，出 JSON/MD/HTML（含整机拓扑） | 换机、扩容、报障时先跑 |
| [`version`](#version) | 打印版本 | 提 issue 时附上 |

**二、检查与发现** — 动手之前先确认环境和目标

| 命令 | 用途 | 何时用 |
|---|---|---|
| [`preflight`](#preflight) | 环境自检：内核、BTF、BPF 权限、依赖、目标进程可达 | attach 前先跑，失败给可执行的修复建议 |
| [`validate`](#validate) | 校验配置 / profile 文件 | 只读；不碰目标进程 |
| [`discover`](#discover) | 发现目标进程并给出 attach 计划（默认 dry-run） | 看清会挂到哪些 PID/so 再动手 |
| [`pids`](#pids) | 按 profile 找目标 PID | 给 attach 的 --pid 用 |

**三、采集** — 产生 spans / metrics / stacks 契约文件（具体观测项见上面的能力矩阵）

| 命令 | 用途 | 何时用 |
|---|---|---|
| [`attach`](#attach) | 采集 host span（uprobe），可选指标、硬件、自动出报告 | 最常用的采集入口 |
| [`attach-tracefs`](#attach-tracefs) | 用 tracefs 方式挂载探针（无 BTF / 兼容路径） | attach 因 BTF 不可用失败时用 |
| [`sample`](#sample) | 只采指标、不在目标进程插 uprobe；但 --driver/--memory/--network 仍加载内核 eBPF，需要 root | 看设备与主机指标 |
| [`stacks`](#stacks) | 按频率采目标进程的内核栈，产出火焰图数据 | 看 CPU 卡在内核哪条路径 |

**四、一条龙** — 发现 + 采集 + 出报告

| 命令 | 用途 | 何时用 |
|---|---|---|
| [`report-once`](#report-once) | 发现 + 采集 + 出报告一条龙 | 新手一条命令出结果 |

**五、分析与呈现** — 只读已有数据，不重新采集

| 命令 | 用途 | 何时用 |
|---|---|---|
| [`diagnose`](#diagnose) | 对一次 run 做阈值判定，给结论 + 证据 | 报告顶部的「判定与证据」就是它 |
| [`report`](#report) | 由已有 run 生成单文件 HTML / Markdown，可按类别导出 | 不重新采集，只重新呈现 |
| [`chapters`](#chapters) | 一个命令出每个分类的单独报告 + index.html | 要分册给人看时用 |
| [`ops`](#ops) | 解析 msprof op-level trace，出算子级报告（采集见 docs/MSPROF-COLLECT.md） | 算子级定位，需已有 trace |
| [`trace`](#trace) | 把 spans.jsonl 按 trace 分组打印，用于单请求追踪 | 排查单个请求的调用链 |
| [`analytics`](#analytics) | 对 metrics 做聚合分析，可 csv/json、可按维度分组 | 自己算 P95/分维度账 |
| [`compare`](#compare) | A/B 两次 run 对比（按速率，不按计数） | 改配置/改版本前后对比 |
| [`metrics`](#metrics) | 把 metrics.jsonl 导成 Prometheus 文本，或起一个 /metrics 端口 | 接 Prometheus / Grafana |

## 采集方式与权限

三种采集面，权限和侵入性完全不同。把 "sample 不挂探针" 理解成 "什么也不挂" 是错的：
`sample` 只是不在目标进程里插 uprobe，它的 eBPF 源照样加载内核程序。

| 采集面 | 谁在用 | 挂在哪 | 侵入性 | 权限 |
|---|---|---|---|---|
| 用户态 uprobe | `attach`（默认） | 目标进程的 CANN/ACL/HCCL 函数 | 改目标进程代码段（只读插桩） | root / CAP_SYS_ADMIN |
| 内核 eBPF | `attach --metrics-*`、`sample --driver/--memory/--network` | kprobe + tracepoint（ioctl、HDC、DMA/IOVA、memcpy、tcp） | 不进目标进程，挂内核 | root / CAP_BPF |
| 外部工具 / 文件 | `npu-smi`、DCMI、`msprof`、procfs/sysfs、Prometheus | 独立进程或文件系统 | 不碰目标进程 | root（npu-smi、msprof）或普通读权限 |

因此：`sample --driver --pid <pid>` 的权限要求与 `attach --metrics-driver` **完全一样**，
区别只是 `sample` 不产出 `spans.jsonl`。

`--msprof` 属于第三类：它拉起外部 `msprof` 进程做 system profiling，
所以 "host 上没有 msprof" 与 eBPF 权限无关——toolkit 通常装在容器里，需要 `--msprof-container`。

## 采集能力矩阵

命令少是因为**观测项是参数，不是命令**：`attach` 顺带采指标，`sample` 只采指标。
下表是全部观测项与对应开关（间隔下限来自代码，低于下限会被拒绝或降级）。

| 观测项 | 采集方式 | `attach` | `sample` | 间隔下限 |
|---|---|---|---|---|
| host span（ACL/HCCL/rts* 调用） | uprobe | 默认开 | — | 事件驱动 |
| 阻塞 off-CPU / futex | tracepoint | `--blocking` | — | 事件驱动 |
| NPU 标量（利用率/频率/HBM/温度/功耗/ECC/电压/PCIe） | npu-smi / DCMI | `--metrics --metrics-npu-backend` | `--npu-smi --dcmi` | 5s |
| DCMI 扩展标量（AIVector/AICPU/CtrlCPU/NPU、clock、HBM 带宽/温度） | dcmi_probe | `--metrics-dcmi-ext` | `--dcmi-ext` | 5s |
| HCCS 被动计数 | `npu-smi -t hccs` | `--metrics-hccs` | `--hccs` | 10s（10s 仅供诊断） |
| 驱动层（ioctl/HDC/门铃/DMA-IOVA） | kprobe + tracepoint | `--metrics-driver` | `--driver` | 事件驱动 |
| 内存 / IOMMU（memcpy 尺寸、IOVA 路径、rcache） | eBPF | `--metrics-memory` | `--memory` | 事件驱动 |
| 网络（tcp send/recv、重传、丢包、dev_queue_xmit） | eBPF | `--metrics-network` | `--network` | 事件驱动 |
| 进程 CPU / RSS | procfs | `--metrics-proc` | `--pid` | 跟随 `--metrics-interval` |
| 主机（CPU/load/mem/PSI/disk/net/thermal/freq） | procfs + sysfs | `--metrics-system` | `--system` | 跟随 `--metrics-interval` |
| cgroup v2 | cgroupfs | `--metrics-cgroup` | `--cgroup` | 跟随基础间隔 |
| Prometheus（Orinfer / vLLM 等） | HTTP 拉取 | `--prometheus --prometheus-include` | `--prometheus --include` | 跟随基础间隔 |
| AI Core 利用率 | msprof system profiling | — | `--msprof --msprof-devices` | 30s |
| 内核栈（火焰图） | perf_event | — | 用 `stacks` 命令 | 99Hz 建议 |
| 算子级 trace（FLOPs/bytes/duration） | msprof trace | `report --msprof-trace` | 用 `ops` 命令 | 离线解析 |
| 机器清单（CPU/内存/PCI/网卡/盘/NPU/HCCS 拓扑） | sysfs + DMI + npu-smi | — | 用 `baseline` 命令 | 一次性 |

`attach` 侧的指标默认跟随 profile（`--metrics auto`）；要全部打开就显式给全部 `--metrics-*`。
`sample` 至少给一个来源，否则不会产出任何东西。

## 已知限制与异常

这些都实测过，写在这里避免重复踩：

| 场景 | 现象 | 现状 |
|---|---|---|
| 缺 `dcmi_probe` 时请求 `--dcmi-ext` | 以前会**中止整个采集** | 已改：只跳过 DCMI 并 `WARN`，其余源照采 |
| `sample --msprof` 但 host 无 msprof | 采不到利用率，以前仍报 `status=completed` | 已改：`status=degraded` + 提示 `--msprof-container` |
| `report-once --pid auto` | 报 `auto-detection is not supported`，而 `attach` 支持 auto | 设计如此：`report-once` 要先采 span 再采栈，必须给显式 PID |
| `stacks --pid auto` 对 orinfer | auto 只认 vllm 命名，拒绝采样 | 用显式 PID |
| `report` 里没有火焰图 | `attach` 不采内核栈，`report` 要 `--stacks` 才有 | 先跑 `stacks`，再 `report --stacks <dir>` |
| `discover` / `attach-tracefs` 默认 profile | 默认 `vllm-ascend` 会把 orinfer 排除 | 加 `--profile orinfer` |
| `trace` 视图无 trace_id | `traces=0 untraced=N` | 不是 bug：没有 context socket 时天然为空 |
| `compare` 候选 run 缺 manifest window | 报 `run window unknown` | 用两个完整 run 对比 |
| 采样下限 | npu-smi/DCMI-ext 5s、HCCS 10s、msprof 30s，设小了被拒或降级 | 按上限配置 |

## 一、机器与版本

先确认机器是什么、工具是什么版本。

### baseline

**扫机器静态清单，出 JSON/MD/HTML（含整机拓扑）**

```bash
cann-ebpf baseline --format json,md,html --out baseline --dmi
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-dmi` | 开关 | allow dmidecode for DIMM details (needs root; failure only degrades) | — |
| `-format` | string | comma-separated output formats: json,md,html | "json" |
| `-no-redact` | 开关 | emit raw serial numbers and MACs | is redacted |
| `-out` | string | output path base; writes <out>.<format> | "baseline" |
| `-proc-root` | string | procfs root override | "/proc" |
| `-sys-root` | string | sysfs root override | "/sys" |
| `-timeout` | duration | per-command timeout | 5s |

### version

**打印版本**

```bash
cann-ebpf version
```

（无参数）

## 二、检查与发现

动手之前先确认环境和目标。

### preflight

**环境自检：内核、BTF、BPF 权限、依赖、目标进程可达**

```bash
cann-ebpf preflight --json
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-json` | 开关 | json output | — |

### validate

**校验配置 / profile 文件**

```bash
cann-ebpf validate --config profiles/vllm-ascend.yaml
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-config` | string | config or profile path | — |
| `-json` | 开关 | json output | — |

### discover

**发现目标进程并给出 attach 计划（默认 dry-run）**

```bash
cann-ebpf discover --profile vllm-ascend --json
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-config` | string | explicit config/profile path | — |
| `-dry-run` | 开关 | discovery only; attach is not implemented in M0 | true |
| `-json` | 开关 | json output | — |
| `-max-processes` | int | override max processes | — |
| `-pid` | int | target pid | — |
| `-proc-root` | string | procfs root | "/proc" |
| `-profile` | string | profile name, path, or auto | — |
| `-profiles-dir` | string | profiles directory | "profiles" |

### pids

**按 profile 找目标 PID**

```bash
cann-ebpf pids --profile vllm-ascend --json
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-json` | 开关 | print JSON | — |
| `-profile` | string | vllm-ascend, orinfer, or auto | "vllm-ascend" |

## 三、采集

产生 spans / metrics / stacks 契约文件（具体观测项见上面的能力矩阵）。

### attach

**采集 host span（uprobe），可选指标、硬件、自动出报告**

```bash
cann-ebpf attach --profile vllm-ascend --duration 10m --out runs/ebpf-x
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-all` | 开关 | attach every process matched by the profile | — |
| `-blocking` | string | host blocking probes: auto\|on\|off (sched_switch off-CPU and futex_wait) | "auto" |
| `-context-socket` | string | override Unix socket for vLLM batch/request context | — |
| `-device-jsonl` | string | external msPTI collector device.jsonl to import into the run directory | — |
| `-duration` | duration | capture duration | 10s |
| `-hardware` | string | coarse hardware sampling: auto\|on\|off | "auto" |
| `-hardware-backend` | string | hardware backend: npu-smi (default) or dcmi (requires dcmi_probe) | — |
| `-hardware-interval` | duration | hardware sampling interval override (default: profile hardware.interval_s) | — |
| `-json` | 开关 | json summary | — |
| `-metrics` | string | integrated cann.metrics.v1 sampling: auto\|on\|off | "auto" |
| `-metrics-cgroup` | value | cgroup v2 path to sample (repeatable) | — |
| `-metrics-dcmi-ext` | 开关 | sample extended DCMI scalar metrics (AIVector/AICPU/CtrlCPU/NPU, clocks, HBM bandwidth/temperature, ECC, voltage, PCIe, health errors) | — |
| `-metrics-dcmi-ext-interval` | duration | DCMI extended sampling interval (minimum 5s) | 10s |
| `-metrics-driver` | 开关 | also collect NPU driver-layer eBPF metrics (kprobes + ioctl tracepoints) | — |
| `-metrics-hccs` | 开关 | sample passive HCCS lane counters via npu-smi info -t hccs -i N -c 0 | — |
| `-metrics-hccs-interval` | duration | HCCS passive sampling interval (minimum 10s; 10s is diagnostic only) | 30s |
| `-metrics-interval` | duration | base interval for DCMI, process, cgroup, system and Prometheus metrics | 1s |
| `-metrics-memory` | 开关 | also collect memory/IOMMU eBPF metrics (memcpy size mix, IOVA paths, rcache hit rate, allocation mode) | — |
| `-metrics-network` | 开关 | also collect network eBPF metrics (tcp send/recv, retransmit, loss, dev_queue_xmit) | — |
| `-metrics-npu-backend` | string | NPU metrics backend: auto\|dcmi\|npu-smi\|both\|off | "auto" |
| `-metrics-proc` | 开关 | also sample CPU/RSS for the discovered target PIDs | — |
| `-metrics-system` | 开关 | also sample host CPU/load/memory/PSI/disk/net/thermal/frequency metrics | — |
| `-min-duration` | duration | minimum span duration | — |
| `-no-context` | 开关 | disable contextfeed/plugin socket; use pure-eBPF spans only | — |
| `-output` | string | output directory | — |
| `-pid` | string | comma-separated target PIDs, or 'auto' (default: auto) | — |
| `-preflight` | string | environment preflight before attach: enforce\|warn\|off | "enforce" |
| `-proc-root` | string | procfs root for discovery | "/proc" |
| `-profile` | string | profile name or path | "vllm-ascend" |
| `-profiles-dir` | string | profiles directory | "profiles" |
| `-prometheus` | value | Prometheus endpoint as [name=]http(s)://host/metrics (repeatable) | — |
| `-prometheus-include` | value | Prometheus metric-name allowlist regex (repeatable) | — |
| `-python-batch` | 开关 | enable read-only pure-eBPF vLLM SchedulerOutput batch probe | — |
| `-python-batch-lib` | string | explicit libpython3.12.so path for --python-batch | — |
| `-python-batch-max-events` | int | maximum batch ring-buffer events retained per worker | 20000 |
| `-python-batch-offsets` | string | CPython/vLLM offset bundle JSON (default: embedded pinned profile) | — |
| `-python-batch-require-type` | string | required batch owner type substring | "SchedulerOutput" |
| `-report` | string | generate HTML after capture: off\|auto\|<path> | "off" |
| `-report-max-spans` | int | maximum scatter points embedded in the auto report; 0 keeps all | 20000 |
| `-report-title` | string | auto report title override | — |

### attach-tracefs

**用 tracefs 方式挂载探针（无 BTF / 兼容路径）**

```bash
cann-ebpf attach-tracefs --duration 30s --json
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-dry-run` | 开关 | resolve and list probes without attaching | — |
| `-duration` | duration | capture duration | 10s |
| `-json` | 开关 | json summary | — |
| `-only` | string | comma-separated function names or categories to attach | — |
| `-output` | string | output directory | — |
| `-pid` | int | target pid (required) | — |
| `-profile` | string | profile name or path | "vllm-ascend" |
| `-profiles-dir` | string | profiles directory | "profiles" |

### sample

**只采指标、不在目标进程插 uprobe；但 --driver/--memory/--network 仍加载内核 eBPF，需要 root**

```bash
cann-ebpf sample --out runs/met --npu-smi --npu-smi-ext --system --interval 5s
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-cgroup` | value | cgroup v2 path to sample (repeatable) | — |
| `-dcmi` | 开关 | sample the dcmi_probe backend | — |
| `-dcmi-ext` | 开关 | sample extended DCMI fields: AIVector/AICPU/CtrlCPU/NPU utilisation, clocks, HBM bandwidth/temperature, ECC, voltage, PCIe errors, health error count (10s interval) | — |
| `-dcmi-ext-interval` | duration | DCMI extended sampling interval (minimum 5s) | 10s |
| `-driver` | 开关 | sample NPU driver-layer eBPF metrics (kprobes + ioctl tracepoints; requires --pid) | — |
| `-duration` | duration | collection duration; 0 means until SIGINT/SIGTERM | — |
| `-hccs` | 开关 | sample passive HCCS lane counters via npu-smi info -t hccs -i N -c 0 (30s interval) | — |
| `-hccs-interval` | duration | HCCS passive sampling interval (minimum 10s; 10s is diagnostic only) | 30s |
| `-include` | value | Prometheus metric-name allowlist regex (repeatable) | — |
| `-interval` | duration | base sampling interval | 1s |
| `-json` | 开关 | print a JSON result summary | — |
| `-memory` | 开关 | sample memory/IOMMU eBPF metrics: memcpy size mix, IOVA alloc/free paths, rcache hit rate, allocation mode (requires --pid) | — |
| `-msprof` | 开关 | sample AI Core pipe utilisation via msprof system profiling (sample-based; attaches to a running device, no restart) | — |
| `-msprof-container` | string | docker container that holds the CANN toolkit (msprof runs inside it); empty runs msprof on the host | — |
| `-msprof-devices` | string | comma separated device ids for msprof (empty = 0..7) | — |
| `-msprof-interval` | duration | msprof sampling interval (minimum 30s) | 1m0s |
| `-network` | 开关 | sample network eBPF metrics: tcp send/recv, retransmit, loss, dev_queue_xmit (requires --pid) | — |
| `-npu-smi` | 开关 | sample npu-smi info (minimum interval 5s) | — |
| `-npu-smi-ext` | 开关 | sample extended npu-smi fields: clocks, HBM bandwidth util, ECC, voltage, PCIe errors (30s interval) | — |
| `-out` | string | output directory for metrics.jsonl and metrics.meta.json (required) | — |
| `-pid` | value | process id to sample from /proc (repeatable) | — |
| `-prometheus` | value | Prometheus endpoint as [name=]http(s)://host/metrics (repeatable) | — |
| `-system` | 开关 | sample host metrics from procfs and sysfs | — |

### stacks

**按频率采目标进程的内核栈，产出火焰图数据**

```bash
cann-ebpf stacks --pid auto --duration 30s --freq 99 --out runs/stacks-x
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-duration` | duration | sampling duration (must be > 0) | 30s |
| `-freq` | int | sampling frequency in Hz (1..999) | 99 |
| `-kernel-filter` | string | kernel stack filter: all or npu | "all" |
| `-out` | string | output run directory | runs/stacks-<UTC timestamp> |
| `-pid` | value | target host PID (repeatable), or auto to select the vLLM process tree | — |
| `-profile` | string | discovery profile used by --pid auto | "vllm-ascend" |
| `-raw` | 开关 | also write raw addresses to stacks.jsonl | — |
| `-symbols` | string | kernel symbol category rules YAML; a missing file uses built-in defaults | "profiles/kernel-symbols.yaml" |

## 四、一条龙

发现 + 采集 + 出报告。

### report-once

**发现 + 采集 + 出报告一条龙**

```bash
cann-ebpf report-once --pid auto --duration 10m --out runs/once-x
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-duration` | duration | collection duration | 10m0s |
| `-freq` | int | stack sampling frequency in Hz (1..999) | 99 |
| `-metrics` | string | metrics mode: auto\|on\|off | "auto" |
| `-no-stacks` | 开关 | skip kernel stack sampling / flamegraph | — |
| `-out` | string | new output directory (required) | — |
| `-pid` | value | target host PID (repeatable; pass all vLLM frontend/EngineCore/Worker PIDs) | — |
| `-profile` | string | vllm-ascend or orinfer | "vllm-ascend" |
| `-profiles-dir` | string | profile directory | "profiles" |

## 五、分析与呈现

只读已有数据，不重新采集。

### diagnose

**对一次 run 做阈值判定，给结论 + 证据**

```bash
cann-ebpf diagnose --input runs/ebpf-x --json
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-batch-id` | string | only spans with this batch_id | — |
| `-device-container-id` | string | container id used to translate device pid/tid to host ids | — |
| `-device-tolerance` | duration | max host/device API start skew for the M3 join | 100碌s |
| `-end-ns` | int | window end in monotonic ns | — |
| `-futex-ratio` | float | futex/wall threshold for host_lock_contention | 0.3 |
| `-hbm-free-pct` | float | HBM free percentage threshold for hbm_pressure | 5 |
| `-input` | string | run directory or spans.jsonl path | — |
| `-json` | 开关 | json output | — |
| `-last` | duration | window of the last duration before the newest span | — |
| `-offcpu-ratio` | float | off-CPU/wall threshold for host_lock_contention | 0.5 |
| `-out` | string | write the report to this file instead of stdout | — |
| `-pid` | string | comma-separated PIDs | — |
| `-request-id` | string | only spans whose request_ids contain this ID | — |
| `-run` | string | alias for --input (run directory) | — |
| `-slow-threshold` | duration | minimum duration for the evidence list | 1ms |
| `-start-ns` | int | window start in monotonic ns (same domain as span start_ns) | — |
| `-tid` | string | comma-separated TIDs | — |
| `-top` | int | maximum rows per ranking | 10 |
| `-trace-id` | string | only spans with this trace_id | — |

### report

**由已有 run 生成单文件 HTML / Markdown，可按类别导出**

```bash
cann-ebpf report --input runs/x --groups device,driver --format html,md --out r.html
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-ab-a` | string | run directory for A/B side A (optional) | — |
| `-ab-b` | string | run directory for A/B side B (optional) | — |
| `-ab-workload-id` | string | fixed workload id shared by A/B runs | — |
| `-browser` | string | browser executable for --images (default: auto-detect Chrome/Chromium/Edge) | — |
| `-buckets` | int | number of time buckets used by the heatmap and device busy chart | 160 |
| `-device-container-id` | string | container id used to translate device pid/tid when pidmap.json is absent | — |
| `-device-mode` | string | device embedding: matched or none | "matched" |
| `-events` | string | events.jsonl with deployment/change annotations (optional) | — |
| `-format` | string | report output formats: html, md, pdf or a combination | "html" |
| `-groups` | string | only export these categories, comma separated (see --list-groups) | — |
| `-groups-format` | string | format of --list-groups output: md, json or csv | "md" |
| `-groups-out` | string | write the --list-groups output to this file instead of stdout | — |
| `-images` | 开关 | also render a PNG of each exported document (needs a browser; used by the Markdown export) | — |
| `-input` | string | run directory or spans.jsonl path | — |
| `-list-groups` | 开关 | print the export categories and exit | — |
| `-max-lanes` | int | maximum number of TID lanes embedded in the timeline | 64 |
| `-max-series` | int | maximum number of metric series embedded in the report | 1024 |
| `-max-spans` | int | maximum scatter points embedded in the HTML; 0 keeps all spans | 20000 |
| `-metrics` | string | metrics.jsonl path or metrics run directory (optional) | — |
| `-min-duration` | duration | minimum span duration shown on the timeline | 50碌s |
| `-msprof-dur-unit` | string | unit of the trace dur field: ns, us or ms (msprof task durations are us) | "us" |
| `-msprof-tokens` | int | generated tokens covered by --msprof-trace; enables per-token columns | — |
| `-msprof-trace` | string | msprof Chrome-trace JSON (mindstudio_profiler_output/msprof_*.json or its parent dir) to add op-level charts | — |
| `-offcpu` | string | offcpu.jsonl with exact off-CPU intervals (optional) | — |
| `-ops` | string | ops.jsonl with per-op FLOPs/bytes evidence for Roofline (optional) | — |
| `-otel` | string | otel.jsonl with cross-service trace spans (optional) | — |
| `-out` | string | write the standalone HTML report to this file | "report.html" |
| `-roofline-dtype` | string | dtype associated with the Roofline peak values | — |
| `-roofline-peak-gbps` | float | verified reference peak GB/s for Roofline | — |
| `-roofline-peak-tflops` | float | verified reference peak TFLOPS for Roofline | — |
| `-slow-threshold` | duration | slow span threshold used by the CDF, heatmap and evidence counters | 1ms |
| `-split` | string | write one file per category into this directory, plus index.html | — |
| `-stacks` | string | stacks run directory or stacks.folded path (optional) | — |
| `-sweep` | string | sweep.json manifest for the load-latency view (optional) | — |
| `-title` | string | report title | — |
| `-top` | int | maximum number of functions in the TopN chart | 15 |
| `-topology-root-service` | string | optional observed root service for topology | — |

### chapters

**一个命令出每个分类的单独报告 + index.html**

```bash
cann-ebpf chapters --input runs/x --metrics runs/x/metrics.jsonl --out runs/x/chapters
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-browser` | string | browser executable for --images (default: auto-detect) | — |
| `-format` | string | output formats per chapter: html, md, pdf or a combination | "html,md" |
| `-groups` | string | limit to these categories (comma separated; default all) | — |
| `-images` | 开关 | also render a PNG per chapter (needs a browser) | — |
| `-input` | string | run directory or spans.jsonl path | — |
| `-max-series` | int | maximum number of metric series embedded per chapter | 1024 |
| `-metrics` | string | metrics.jsonl path or metrics run directory (optional) | — |
| `-min-duration` | duration | minimum span duration shown on the timeline | 50碌s |
| `-out` | string | output directory | <input>/chapters |
| `-slow-threshold` | duration | slow span threshold used by the CDF, heatmap and evidence counters | 1ms |
| `-stacks` | string | stacks run directory or stacks.folded path (optional) | — |
| `-title` | string | report title | — |
| `-top` | int | maximum number of functions in the TopN chart | 15 |

### ops

**解析 msprof op-level trace，出算子级报告（采集见 docs/MSPROF-COLLECT.md）**

```bash
cann-ebpf ops --dur-unit us --tokens 128 --html ops.html msprof_*.json
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-dur-unit` | string | unit of the trace dur field: ns, us or ms (msprof task durations are us) | "ns" |
| `-html` | string | write a self-contained HTML report (inline SVG charts) to this path | — |
| `-json` | 开关 | machine-readable JSON output | — |
| `-tokens` | int | tokens generated in the trace window; enables per-token columns | — |
| `-top` | int | show only the top N name/thread rows (0 = all) | — |

### trace

**把 spans.jsonl 按 trace 分组打印，用于单请求追踪**

```bash
cann-ebpf trace --input runs/x/spans.jsonl --trace-id abc --limit 20
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-input` | string | spans.jsonl path | — |
| `-json` | 开关 | json output | — |
| `-limit` | int | maximum traces to show (0 = all) | 20 |
| `-trace-id` | string | only show one trace_id | — |

### analytics

**对 metrics 做聚合分析，可 csv/json、可按维度分组**

```bash
cann-ebpf analytics --input runs/x --group-by lane,handler --format csv
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-device` | string | only this device | — |
| `-format` | string | output format: csv or json | "csv" |
| `-group-by` | string | extra dimensions to split by, e.g. 'lane,handler' | — |
| `-input` | string | metrics.jsonl path or a run directory containing it | — |
| `-label` | string | label filters as k=v,k2=v2 | — |
| `-metric` | string | metric name glob, e.g. 'npu_hccs_*' (empty = all) | — |
| `-out` | string | output file (empty = stdout) | — |
| `-percentiles` | string | comma separated percentiles on a 0-100 scale, e.g. 50,95,99,99.9 | "50,95,99" |
| `-source` | string | only this source | — |
| `-verdicts` | 开关 | emit structured verdicts (conclusions with evidence) instead of rows | — |
| `-window` | duration | aggregation window | 1m0s |

### compare

**A/B 两次 run 对比（按速率，不按计数）**

```bash
cann-ebpf compare --baseline runs/a --candidate runs/b --json
```

```text
usage: cann-ebpf compare --baseline <run> --candidate <run> \
         [--baseline-metrics <dir>] [--candidate-metrics <dir>] [--json]
```

（无参数）

### metrics

**把 metrics.jsonl 导成 Prometheus 文本，或起一个 /metrics 端口**

```bash
cann-ebpf metrics --input runs/x --listen 127.0.0.1:9101
```

| 参数 | 类型 | 说明 | 默认 |
|---|---|---|---|
| `-input` | string | run directory or parent directory containing run directories | — |
| `-listen` | string | serve metrics on this address, e.g. 127.0.0.1:9101 | — |
| `-out` | string | write metrics text to this file instead of stdout | — |
