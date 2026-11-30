# cann-ebpf

CANN / vLLM-Ascend 的**主机侧只读观测工具**：用 eBPF uprobe 记录主机侧 CANN 调用和阻塞，用 `sample` 采指标，用 `report` 生成离线 HTML。

> 在线演示（GitHub Pages）：<https://liruilongs.github.io/cann-ebpf/> — 用真实 10 分钟 run 数据渲染 68 张指标图表。

## 能做什么

| 能力 | 命令 | 说明 |
|---|---|---|
| 环境检查 | `cann-ebpf preflight` | 只读，检查内核/权限/探针依赖 |
| 进程/符号发现 | `cann-ebpf discover` | 只读，不 attach |
| host span | `cann-ebpf attach` | uprobe 记录 CANN host 调用，不重启目标进程 |
| off-CPU / futex | `cann-ebpf attach --blocking on` | 记录 host 阻塞 |
| 硬件基础指标 | `cann-ebpf sample --npu-smi` | HBM/AICore/功耗/温度 |
| HBM 扩展指标 | `cann-ebpf sample --npu-smi-ext` | 频率、ECC、电压、PCIe 错误、HBM 利用率（30s 周期） |
| DCMI 扩展指标 | `cann-ebpf sample --dcmi-ext` | DCMI 直读 AIVector/AICPU/CtrlCPU/NPU、频率、HBM 温度、ECC、电压、PCIe、health error（10s 周期） |
| HCCS 被动计数 | `cann-ebpf sample --hccs` | 逐 lane 的 tx/rx bytes/packets、retry、error、link speed（30s 周期，不执行 hccs-bw） |
| NPU 驱动层指标 | `cann-ebpf sample --driver --pid <pid>` | ioctl、DMA/IOVA、HDC、SVM/XSMEM、任务提交；无符号时显式 unavailable |
| **内核栈火焰图** | `cann-ebpf stacks` | 对目标 host 进程做 99Hz 内核栈采样，输出 `stacks.folded` |
| 进程/cgroup/system 指标 | `cann-ebpf sample` | procfs、cgroup v2、主机系统 |
| Prometheus 指标 | `cann-ebpf sample --prometheus ...` | vLLM/Orinfer 等 endpoint |
| 离线报告 | `cann-ebpf report` | 只读，生成单文件 HTML |
| host-only 诊断 | `cann-ebpf diagnose` | 只读，JSON/Markdown |
| Prometheus exporter | `cann-ebpf metrics` | 导出已有 run 的 `cann_ebpf_*` 指标 |
| 压测客户端 | `scripts/run_sweep.sh` | 会发负载；不重启服务；有 `sweep.json` 时出 `load_latency` |

典型用途：

- 看某个 CANN 调用在主机侧花了多久、是否卡在锁/调度；
- 看 host 内核在 NPU 驱动、ioctl、DMA、SMMU、网络、调度路径上的 hot path；
- 看 HBM/AICore/功耗/温度/ECC/PCIe 等硬件状态；
- 把一次 run 的 span、指标、火焰图合成离线 HTML，事后分析。

## 架构

```mermaid
flowchart TB
  subgraph collect["采集层（一次 run，进程内）"]
    direction LR
    E1["host uprobe<br/>37 个 CANN 函数"]
    E2["驱动 kprobe<br/>32 个探针"]
    E3["tracepoint<br/>ioctl / mmap / futex / sched"]
    E4["perf_event<br/>内核栈采样"]
    X1["npu-smi<br/>info / ext / hccs / sensors / topo"]
    X2["DCMI helper<br/>dcmi_probe"]
    X3["msprof<br/>system profiling"]
    X4["procfs / sysfs"]
    X5["Prometheus scrape"]
  end

  subgraph model["数据模型"]
    direction LR
    M1["Span<br/>cann.span.v1"]
    M2["Point<br/>cann.metrics.v1"]
    M3["Sample<br/>cann.hardware.v1"]
  end

  subgraph store["存储（文件系统，无索引）"]
    S1[("runs/&lt;run-id&gt;/<br/>manifest.json · spans.jsonl<br/>metrics.jsonl · device.jsonl<br/>pidmap.json · stacks.folded")]
  end

  subgraph analyze["分析层（每次全量重算）"]
    direction LR
    A1["diagnose<br/>spans → verdicts"]
    A2["report<br/>→ 单文件 HTML"]
    A3["analytics<br/>窗口分位/速率<br/>cann.observation.v1"]
    A4["export<br/>→ Prometheus 文本"]
  end

  O1["离线 HTML 报告"]
  O2["Prometheus /metrics"]
  O3["CSV / JSON"]

  E1 --> M1
  E2 --> M2
  E3 --> M2
  E4 --> S1
  X1 --> M3
  X2 --> M3
  X3 --> M2
  X4 --> M2
  X5 --> M2
  M3 --> M2
  M1 --> S1
  M2 --> S1
  S1 --> A1
  S1 --> A2
  S1 --> A3
  S1 --> A4
  A1 --> A4
  A2 --> O1
  A3 --> O3
  A4 --> O2
```

所有子命令（共 14 个）各自独立、跑完即退出；主流程是：`discover` / `preflight` / `pids` → 采集 `attach` / `trace` / `stacks` / `sample` → 分析 `diagnose` / `report` / `analytics` / `metrics`。
细节、每层职责与当前短板见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)。

## 运行环境

### 构建环境

- Go **1.24**（当前构建验证：go1.24.11）
- `CGO_ENABLED=0`
- 交叉编译目标：`GOOS=linux GOARCH=arm64`
- 纯 Go 二进制，目标机不需要 Python 才能运行 `preflight`/`discover`/`attach`/`sample`/`report`/`diagnose`
- 可选脚本 `scripts/run_sweep.sh` 使用 Python 3 跑压测客户端

### 目标机

- Linux **arm64**
- 已验证内核：**5.10.0-136...oe2203sp1.aarch64**（openEuler 22.03 系列）
- 8× **Ascend 910B2**
- 已验证 CANN：**9.0.1** 和 **9.2.0**
- 目标服务：vLLM-Ascend / Orinfer v4.1
- 硬件指标依赖：`npu-smi`（或 DCMI helper）
- 内核栈火焰图依赖：`perf_event` + `/proc/kallsyms` 可读

### 权限与内核能力

`attach` / `stacks` 需要：

- root，或 `CAP_BPF` + `CAP_PERFMON`（按内核版本）
- BPF、uprobe、tracefs、perf_event 可用
- `/proc/kallsyms` 可读（火焰图符号化）
- 能看到目标进程的 host PID/线程（容器内 PID 需先映射到 host PID）

`sample` 的 Prometheus 源需要能访问对应 `/metrics` endpoint；`report` 完全离线，不联网。

### 资源

- 10 分钟 host 采集的 `spans.jsonl` 约 **200MB**
- 同一份报告 HTML 约 **8–9MB**
- 火焰图 `stacks.folded` 约几百 KB
- 采样频率默认：host stack `99Hz`，metrics 基础间隔 `1s`，`--npu-smi-ext` 默认 `30s`，`--dcmi-ext` 默认 `10s`，`--hccs` 默认 `30s`

## 快速开始

### 1. 构建

Windows 上交叉编译：

```powershell
$env:CGO_ENABLED = "0"
$env:GOOS = "linux"
$env:GOARCH = "arm64"
go build -buildvcs=false -trimpath -o dist/cann-ebpf-linux-arm64 ./cmd/cann-ebpf
```

目标机需要 root 或对应 CAP/内核选项，具体见 [docs/USAGE.md](docs/USAGE.md)。

### 2. 环境检查

```bash
./cann-ebpf-linux-arm64 preflight
```

### 3. 发现目标

```bash
./cann-ebpf-linux-arm64 discover --profile vllm-ascend --profiles-dir profiles --dry-run
```

### 4. 采 host span + 指标

```bash
OUT="runs/ebpf-$(date -u +%Y%m%dT%H%M%SZ)"

./cann-ebpf-linux-arm64 attach \
  --pid auto \
  --profile vllm-ascend \
  --profiles-dir profiles \
  --duration 30s \
  --blocking on \
  --hardware on \
  --metrics auto \
  --output "$OUT"
```

### 5. 生成报告

```bash
./cann-ebpf-linux-arm64 report \
  --input "$OUT" \
  --metrics "$OUT/metrics.jsonl" \
  --out "$OUT/report.html"
```

报告是**只读**的：不会再 attach、不会再采样、不会发请求。

### 一条命令出报告（host span + 火焰图）

Go 子命令 `report-once` 把 attach、stacks、report 串成一条命令。  
**PID 必须自己传，不做自动识别。**

Orinfer（单进程）：

```bash
PID=$(pgrep -f '/opt/orinfer/bin/orinfer serve' | head -1)

cann-ebpf report-once \
  --pid "$PID" \
  --profile orinfer \
  --profiles-dir /opt/cann-ebpf/profiles \
  --duration 10m \
  --out "/var/log/cann-ebpf/runs/report-orinfer-$(date -u +%Y%m%dT%H%M%SZ)"
```

vLLM（多进程）：把 frontend、EngineCore、所有 Worker 的 PID 都传进去。

```bash
PIDS=$(pgrep -f 'vllm serve|VLLM::Worker_TP|VLLM::EngineCore' | sort -u)
PID_ARGS=""
for p in $PIDS; do PID_ARGS="$PID_ARGS --pid $p"; done
echo "PIDS: $PIDS"

cann-ebpf report-once $PID_ARGS \
  --profile vllm-ascend \
  --profiles-dir /opt/cann-ebpf/profiles \
  --duration 10m \
  --out "/var/log/cann-ebpf/runs/report-vllm-$(date -u +%Y%m%dT%H%M%SZ)"
```

产物：

```text
<out>/attach/spans.jsonl
<out>/attach/metrics.jsonl
<out>/stacks/stacks.folded
<out>/report.html
```

它**不发压测请求**；只做只读采集和离线报告。要压测请单独用 `scripts/run_sweep.sh`。

`scripts/report_once.sh` 保留为兼容包装，功能等价；正式入口用 `cann-ebpf report-once`。

### 多进程 PID 辅助：`pids`

`pids` 只列目标 PID，不 attach、不采集：

```bash
cann-ebpf pids --profile vllm-ascend
# 输出：--pid 123 --pid 456 --pid 789 ...

cann-ebpf pids --profile orinfer
# 输出：--pid 1571634
```

直接拼给 `report-once`：

```bash
PID_ARGS=$(cann-ebpf pids --profile vllm-ascend)

cann-ebpf report-once $PID_ARGS \
  --profile vllm-ascend \
  --profiles-dir /opt/cann-ebpf/profiles \
  --duration 10m \
  --out "/var/log/cann-ebpf/runs/report-vllm-$(date -u +%Y%m%dT%H%M%SZ)"
```

需要 JSON：`cann-ebpf pids --profile vllm-ascend --json`。

## 报告里有什么

| 视图 | 状态 | 前提 |
|---|---|---|
| `load_latency` 负载-延迟 | 可用 | 需要 `sweep.json` |
| `off_cpu` 阻塞 | 可用 | host span |
| `operator_treemap` 算子占比 | 可用 | host span |
| `service_topology` 服务拓扑 | 可用 | host span |
| 内核栈火焰图 | 可用 | 需要 `cann-ebpf stacks` 的 `stacks.folded` |

另外有：

- host 时间线、延迟热图、函数排行、尾延迟 cohort
- metrics 小图：CPU/内存/NPU/HBM/ECC/PCIe、Prometheus 指标
- `metrics` 默认最多嵌入 256 个 series；超过会截断

真实 V4.1 十分钟报告（331,993 host spans、72 metrics、内核栈火焰图）：

![真实 V4.1 十分钟报告](docs/images/report-demo.png)

## 报告图表一览（10 分钟真实数据）

数据：`.analysis/full-600s-20261127T1955Z`，**424,737 host spans / 610.2 s 窗口 / 15 个 CANN 函数**，8 × 910B2，DCMI 38 指标、HCCS 9 指标、驱动 13 指标。

每张图都是独立页面（多 HTML 分册，非单文件），下面逐图列出。

### 主机侧 uprobe（eBPF 挂在 libascendcl/libruntime 上）

37 个 CANN 函数的 entry/exit 配对。**不含 AI Core 算子执行时间**，不是算子级。

**host 总览**

![host 总览](docs/assets/report-10m/host-overview.png)

**延迟散点**

![延迟散点](docs/assets/report-10m/host-scatter.png)

**时间热力图**

![时间热力图](docs/assets/report-10m/host-heatmap.png)

**延迟热图**

![延迟热图](docs/assets/report-10m/host-latency-heatmap.png)

**次秒偏移热图**

![次秒偏移热图](docs/assets/report-10m/host-subsecond-heatmap.png)

**函数分位带**

![函数分位带](docs/assets/report-10m/host-bands.png)

**尾 cohort 对比**

![尾 cohort 对比](docs/assets/report-10m/host-cohort.png)

**off-CPU 分布**

![off-CPU 分布](docs/assets/report-10m/host-offcpu.png)

**线程泳道**

![线程泳道](docs/assets/report-10m/host-tidlane.png)

**内核栈火焰图（真火焰图，可点选放大）**

![内核栈火焰图](docs/assets/report-10m/host-flamegraph.png)

横轴=样本数（宽度），纵轴=栈深度，颜色按帧归类；点任意矩形放大到该子树，可搜索高亮。不是 TopN 条形图。

**算子耗时占比**

![算子耗时占比](docs/assets/report-10m/host-treemap.png)

**服务拓扑**

![服务拓扑](docs/assets/report-10m/host-topology.png)


### DCMI 设备指标（能分卡，非 eBPF）

`dcmi_probe_ext` 读设备固件状态快照。每个指标一张图、8 条卡线，缺失采样断线不补 0。

**DCMI 利用率/频率**

![DCMI 利用率/频率](docs/assets/report-10m/dcmi-npu_aicore_utilization_ratio.png)

**DCMI AICore 频率**

![DCMI AICore 频率](docs/assets/report-10m/dcmi-npu_aicore_clock_mhz.png)

**DCMI HBM 使用率**

![DCMI HBM 使用率](docs/assets/report-10m/dcmi-npu_hbm_used_ratio.png)

**DCMI 功耗**

![DCMI 功耗](docs/assets/report-10m/dcmi-npu_power_watts.png)

**DCMI 温度**

![DCMI 温度](docs/assets/report-10m/dcmi-npu_temperature_celsius.png)

**DCMI ECC 单比特错误**

![DCMI ECC 单比特错误](docs/assets/report-10m/dcmi-npu_hbm_ecc_single_bit_errors.png)


### HCCS 卡间链路（能分卡，非 eBPF）

npu-smi 读链路寄存器。tx/rx 是累计 counter；retry/error 应长期为 0。

**HCCS 链路速率**

![HCCS 链路速率](docs/assets/report-10m/hccs-npu_hccs_link_speed.png)

**HCCS TX 字节**

![HCCS TX 字节](docs/assets/report-10m/hccs-npu_hccs_tx_bytes_total.png)

**HCCS 错误**

![HCCS 错误](docs/assets/report-10m/hccs-npu_hccs_error_total.png)


### 驱动层 kprobe（eBPF，能分卡）

驱动 ioctl/HDC/DMA/门铃。ioctl 曲线按 **device（8 卡）** 分；HDC/DMA/门铃仍按 handler 折叠并丢弃 TID。

`*_latency_ns` 是直方图，图上画的是 **p95**（不是均值）。ioctl 的设备号由 eBPF 读参数缓冲得到，所以驱动层现在**能分卡**，见最后一节「驱动分卡」。

**驱动 ioctl**

![驱动 ioctl](docs/assets/report-10m/drv-ioctl.png)

**驱动 HDC**

![驱动 HDC](docs/assets/report-10m/drv-hdc.png)

**驱动 任务门铃**

![驱动 任务门铃](docs/assets/report-10m/drv-task.png)

**驱动 DMA/IOVA**

![驱动 DMA/IOVA](docs/assets/report-10m/drv-dma_iova.png)

**驱动 采集器健康**

![驱动 采集器健康](docs/assets/report-10m/drv-health.png)

**驱动分卡 · ioctl 按卡（实测）**

![驱动分卡](docs/assets/report-fix/drv-card.png)

8 张卡的 ioctl 都走同一个 `/dev/davinci_manager`，fd 推断只能得到 manager，所以设备号只能靠 eBPF 读 ioctl 参数缓冲（`DEV_ARG` 模式，按 `(tid, cmd)` 学习绑定，非零优先）。

实测分布（120s，`npu_ioctl_total`，按计数器增量）：

| 卡 | 占比 |
|---|---:|
| davinci0 | **14.9%** |
| davinci1–7 | **各 12.2%** |

1–7 卡完全均匀、0 卡略高，符合「每卡一个工作线程 + 0 卡承担协调流量」。

两个读图要点：

1. **份额必须按计数器增量算，不能按采样行数**。卡 0 有多个线程，行数口径会把 0 卡放大到 85%，得出完全错误的结论。
2. **「可归属比例」是可信度前提**。本次 49,803 行里只有 5,626 行（11.3%）成功归属，因为 `DEV_ARG` 的 cmd 白名单目前只登记了 `0x401c5801`（910B2 上唯一验证过设备号偏移的命令）。

为什么不能简单加白名单（已实测验证，2026-11-29）：

用 bpftrace 在 `sys_enter_ioctl` 抓取 3 个已知卡号 worker 线程（卡 1 / 2 / 7）的原始参数，dump 了前 **128 字节**：

- 高频 cmd（`0xc01c5800`、`0x401c5801`）的参数头 8 字节恒为 `{0, 1}`，三个卡完全一样；
- 偏移 0–124 内**没有任何一个 u32 等于该线程的卡号**（1/2/7）；
- 形似指针的字段解引用后读出全 0。

结论：设备号**不在 ioctl 顶层参数缓冲区里**，所以「多加几个 cmd、读偏移 0」会把所有设备误归到同一张卡。要扩充覆盖，必须拿到驱动侧 `drv_ascend_intf_ioctl` / `hdcdrv_ioctl` 的结构体定义，确认每个 cmd 的设备号字段位置（或改为读取驱动内部写入路径），而不是靠经验猜偏移。


### 进程 / 主机 / Orinfer（无 BPF，文件与 Prometheus）

procfs/sysfs 是内核维护好的账本，eBPF 读不了；这里如实标注无挂载符号。

这三页**每页都含该分组全部指标的图表**（进程 16 张、主机 51 张、Orinfer 9 张），不是只有索引链接。

**进程指标（16 张图）**

![进程指标索引](docs/assets/report-10m/proc-index.png)

**主机指标（51 张图）**

![主机指标索引](docs/assets/report-10m/system-index.png)

**Orinfer 指标（9 张图）**

![Orinfer 指标索引](docs/assets/report-10m/orinfer-index.png)

### 单文件整图版

上面的图是**多 HTML 分册**（每张图一个页面，加载快）。如果需要一个文件拷走就能开，用单文件版：`report-all-in-one.html`，**148 张图全部内嵌在一个 HTML 里**（ECharts 内嵌、滚动到哪加载到哪），2.1 MB。

![单文件整图版](docs/assets/report-10m/report-all-in-one.png)

## 火焰图（host 内核栈）

`stacks` 采的是**目标 host 进程的内核栈**，回答“采样时刻 CPU 在内核里跑哪条调用链”。

它适合：

- 看 NPU 驱动 / ioctl / DMA / SMMU / 网络 / 锁 / 调度路径的占比；
- 判断主机侧卡在内核哪里；
- 和 span、off-CPU 并列看：span 看 CANN 调用耗时，火焰图看内核 hot path。

它不适合：

- 不能代表 AI Core 的 operator 执行时间；
- 不采用户态 Python/PyTorch/vLLM 栈；
- 样本数是“采样命中次数”，不是请求数、不是精确耗时；
- 不能单独证明 NPU 算子慢。

采集：

```bash
cann-ebpf-linux-arm64 stacks \
  --pid auto \
  --profile vllm-ascend \
  --duration 30s \
  --freq 99 \
  --out runs/stacks-$(date -u +%Y%m%dT%H%M%SZ)
```

产物：

```text
runs/stacks-.../
├── stacks.folded      # root;...;leaf count
└── stacks.meta.json   # samples/unique/stack_fail/coverage
```

出报告（可单独，也可和 host span 一起）：

```bash
cann-ebpf-linux-arm64 report \
  --stacks runs/stacks-20261127T000000Z \
  --out runs/stacks-20261127T000000Z-report.html
```

```bash
cann-ebpf-linux-arm64 report \
  --input runs/ebpf-20261127T000000Z \
  --stacks runs/stacks-20261127T000000Z \
  --out runs/ebpf-20261127T000000Z/report.html
```

报告里的火焰图横轴是样本数，纵轴是栈深度；可点击缩放、搜索函数/模块。看不到栈时明确显示不可用，不画空图。

## 输出文件

一次 `attach` 通常产生：

```text
runs/ebpf-.../
├── spans.jsonl        # host span
├── summary.json       # 汇总
├── summary.md
├── manifest.json      # run 元数据
├── metrics.jsonl      # 可选指标
└── report.html        # report 生成
```

## 压测（可选）

`scripts/run_sweep.sh` 是压测客户端，会占用目标服务容量。

V4 / vLLM：

```bash
VLLM_API_KEY=... sh scripts/run_sweep.sh \
  --workdir runs/sweep-$(date -u +%Y%m%dT%H%M%SZ) \
  --run runs/ebpf-... \
  --report runs/sweep-report.html \
  --tiers 1,2,4,8 \
  --duration 30 --max-tokens 64 \
  --base-url http://127.0.0.1:8905 --model deepseek-v4-flash \
  --bin ./cann-ebpf-linux-arm64 --yes
```

V4.1 / Orinfer（指标前缀是 `orinfer_`；如无鉴权，API_KEY 可传任意非空值）：

```bash
PROM_INCLUDE='^(vllm:|orinfer_)' sh scripts/run_sweep.sh \
  --workdir runs/sweep-$(date -u +%Y%m%dT%H%M%SZ) \
  --run runs/report-... \
  --report runs/sweep-report.html \
  --stacks runs/stacks-... \
  --tiers 1,2,4,8 \
  --duration 10 --max-tokens 32 \
  --base-url http://127.0.0.1:8000 --model deepseek-v4.1 \
  --api-key local --bin ./cann-ebpf-linux-arm64 --yes
```

- `--stacks DIR`：把已有 `stacks.folded` 的火焰图带进压测报告
- `PROM_INCLUDE`：metrics 指标名前缀，默认 `^(vllm:|orinfer_)`
- 生产背景负载高时，`load_latency` 会标 `partial`，不能计算容量 knee

## 案例：8 卡推理服务"显存满、算力空转"的定位

一次真实生产排查（8×910B2 / CANN 9.2.0 / DeepSeek-V4.1 W4A8），症状与最终结论如下。
全程只读采集，未重启服务。

### 现象

| 观测项 | 数值 | 直觉判断 |
|---|---|---|
| HBM 占用 | 91–92% | "显存满了" |
| AICore 利用率 | 0–27%（8 卡不均） | "算力没用满" |
| AIVector 利用率 | 0–59% | 同上 |
| HBM 带宽 | 1% | "数据也没在搬" |
| `requests_running` | 恒定 30–32 | "请求在跑" |
| `requests_waiting` | 0–2 | "也不是排队卡的" |

三者互相矛盾：有请求在跑，却既不算也不搬数据。

### 观测方法

```
cann-ebpf attach --pid <pid> --profile orinfer --duration 90s --output run
cann-ebpf sample --prometheus orinfer=http://127.0.0.1:8000/metrics --interval 5s --duration 310s --out met
cann-ebpf diagnose --input run --json
cann-ebpf analytics --input met --verdicts --window 20s
```

### 证据链

1. **310 秒逐窗口分类**（并发 30–32）：31 个 10 秒窗口中，**17 个（55%）`prompt_tokens` 和
   `generated_tokens` 双双为 0**，而 `requests_running` 始终是 30 左右。真正的活动窗口
   是 prefill 主导（prompt 5k–244k tokens/10s，generated 只有 55–7,751）。
   这个 55% 与并发强相关，复测见下方"关于零 token 窗口的修正"。
2. **设备侧零错误**：8 卡 ECC、PCIe retry/error、HCCS retry/error 全为 0，排除硬件。
3. **真实提交量（`probe_stats.json`，不受采样影响）**，90 秒窗口：

   | 函数 | entries |
   |---|---:|
   | `aclrtLaunchKernelWithHostArgs` | 2,149,771 |
   | `rtsLaunchKernelWithHostArgs` | 2,132,811 |
   | `aclrtRecordEvent` | 619,908 |
   | `aclrtMemcpyAsync` | 339,189 |
   | `HcclAllGather` | 229,517 |
   | `aclmdlRIExecuteAsync` | 14,959 |

   同时段 `generated_tokens` +36,742 → **每生成 1 个 token ≈ 58 次 kernel launch、6.2 次 AllGather**。
   （这个数字描述的是流量的形状，不是时间花在哪；后文"成本拆解"会把它和单次成本一起修正。）
4. **执行资源反复重建**：`aclrtDestroyEvent` 成块爆发（2,656 / 5,312 / 7,968 次一组），
   `handle_churn` 判定实测 510 次/秒，新建 stream 864 次/89s。
5. **host 提交线程打满**：`orinfer-gpu` 线程曾 99.9% CPU，其余时间多在 futex 等待。

### 补充证据：MTP、KV offload 与拷贝粒度

第一轮结论出来后，又从服务自身日志和一次高保真拷贝采样里拿到了更硬的数字，
其中两条**推翻了初步猜测**（这也是把结论写下来的意义）：

| 观察 | 数据 | 结论 |
|---|---|---|
| MTP 投机解码 | 草稿接受率 **71.5%**（每轮提出 4.5、接受 3.2），draft 17,083s vs verification 114,836s | 投机解码**工作正常**，不是空转；验证阶段占 87% 属于预期 |
| KV host offload | `host_resident_bytes ≈ 274 GB`、`host_entries ≈ 2,754–3,298` | 256 GB 的 `--kv-offload-mib` **确实在用**，但 d2h 只有 8.35 GB/60s，不是主要瓶颈 |
| 拷贝粒度 | 60s 内 343,312 次 memcpy、共 23.7 GB（0.40 GB/s），**单次中位仅 1.8 KB**（p90 64 KB） | 拷贝是**细碎且延迟受限**的，不是带宽受限 |
| 请求形态 | prompt 中位 16,448、p90 149,920 tokens；completion 中位 344；TTFT 中位 1.99s | 长上下文 + 长生成，prefill 占比高，解释了"零 token 窗口" |
| 执行缓存 | `/opt/orinfer-cache` 共 325 MB、1,005 个文件，最新写入是 **11-18/19**，本次运行期间零写入 | 排除"每步重新编译图"；缓存是构建产物，不是运行时对象 |

于是根因更精确了：**不是算力不够，也不是带宽不够，而是每 token 的操作数过多、单次操作过小**。

### 结论

**瓶颈是算子粒度：单次工作量太小，任何 pipe 都填不满，设备在 kernel 间隙空转。**

这个结论前后改过三次，过程本身是方法论的记录：

1. 起初看"每 token 58 次 launch"，判断是算子碎片化 —— 没有验证单次成本，属于猜。
2. 用慢尾样本误算成"事件记录 1.87 ms、吃掉 8 个核" —— 全采样重测后推翻：host 合计 <1 核。
3. msprof 显示 mte2 0.62 / mac 0.13，初步判断"访存受限" —— 但再看 8 个窗口：
   吞吐差 23 倍时两个比例几乎不变（mac 0.10–0.14、mte2 0.53–0.63），
   且**最忙的 pipe 也只有 0.57**，说明不是某个 pipe 饱和，而是整体都在空转。

HBM 的 91% 只是 KV cache 的容量水位（其中约 274 GB 已卸载到主机内存），与带宽无关。

### 成本拆解：先证伪"host 提交饱和"，再定位到设备侧访存

上一版把这个案例写成"事件记录 1.87 ms、集合通信 3.03 ms 吃掉 8 个核"，**这是错的**。
错因很具体：`event`/`hccl` 探针的 profile 是 `min_duration_us: 1000`，我们只采到了
**≥1 ms 的慢尾样本**，却把慢尾的 p50 当成全体均值去乘速率。把 submit/event/memory/
sync/hccl 全部改成全采样（`sample_rate 1`、`min_duration_us 0`）重测 65 秒、407 万条 span：

| API | 速率 | p50 | 均值 | 折合占用 |
|---|---:|---:|---:|---:|
| `aclrtLaunchKernelWithHostArgs` | 24.2k /s | 17.4 µs | 19.0 µs | 0.46 核 |
| `aclrtMemcpyAsync` | 5.5k /s | 19.4 µs | 21.5 µs | 0.12 核 |
| `aclrtRecordEvent` | 6.8k /s | 10.5 µs | 12.1 µs | 0.08 核 |
| `HcclAllGather` | 2.6k /s | 73.8 µs | 88.1 µs | 0.23 核 |
| `aclrtSynchronizeStreamWithTimeout` | 0.3k /s | 3.6 µs | 41.6 µs | 0.01 核 |

**host 侧合计不到 1 个核**（机器 192 核），所以"host 提交饱和"不成立；
kernel launch 也确实便宜（19 µs）。

真正的证据在设备侧。用 msprof（sample-based，只读）采同一时刻 25 个 AI Core 与
49 个 AI Vector Core 的 pipe 占用：

| 指标 | 均值 | 最大 | 含义 |
|---|---:|---:|---|
| `npu_ai_core_mte2_ratio`（搬入 L1） | **0.624** | 0.628 | 主要时间在搬数据 |
| `npu_ai_core_mac_ratio`（矩阵计算） | **0.128** | 0.130 | 算的时间只有搬的 1/5 |
| `npu_ai_core_scalar_ratio` | 0.287 | 0.296 | 标量开销偏高 |
| `npu_ai_core_mte1_ratio` | 0.185 | 0.188 | |
| `npu_ai_core_fixpipe_ratio` | 0.050 | 0.052 | |
| `npu_ai_vector_core_memory_bound` | **2.100** | **3.561** | 向量核严重访存受限 |
| `npu_ai_vector_core_vec_ratio` | 0.094 | 0.107 | 向量计算占比很低 |

结论因此改为：**算子整体是访存受限的（mte2 主导、mac 占比低、向量核 memory_bound 2–3.5），
不是 host 慢、也不是 kernel 太多。** 这与"AICore/AIVector 利用率低"完全自洽：
核在等数据，而不是在算。

一个尚未解释的**矛盾点**要留在台面上：npu-smi 报的 `HBM Bandwidth Usage Rate` 只有 1%，
而 msprof 显示 mte2 管道 62% 忙于搬数据。两者至少有一个不准（可能 npu-smi 是瞬时采样、
或统计口径不同）。在有定论前，应以 msprof 的 pipe 占比为准，因为它是按核按周期统计的。

### 关于"零 token 窗口"的修正（可复现性检查）

初版根据一次 310 秒采样写成"31 个窗口中 17 个（55%）既无 prompt 也无 generated tokens"。
后来在**不同负载**下用同样方法复测 300 秒，结果不同：

| 采样 | 并发（requests_running） | 零 token 窗口 | 占比 |
|---|---:|---:|---:|
| 初测（310s） | 30–32 | 17 / 31 | **55%** |
| 复测（300s） | 8–13 | 3 / 30 | **10%** |

所以 **55% 不是稳定属性，而是高并发时段的特征**。两条结论要分开说：

1. 复测确认了**零 token 窗口是真实现象**：那 3 个 10 秒窗口里 `running` 仍是 10，
   但 prompt 与 generated 都是 0，即整整 10 秒没有任何计算。
2. 它的**占比随负载变化**：并发从 30 降到 10 左右后，占比从 55% 掉到 10%。
   因此不能把"55% 时间空转"当作常量，只能说"高并发时会显著空转"。

复测还强化了 workload 形态的判断：几乎每个窗口的 prompt tokens 都在 10 万量级
（100k–282k/10s），而 generated 只有 135–7,984 —— **prefill 主导**这一点是稳定的。

结论不受影响（瓶颈仍是算子粒度、所有 pipe 都 ≤0.63），但**具体数字必须带负载条件**，
否则换个时段就不成立。

### 关键排除：不是 batch 小，是所有 pipe 都没跑满

为了区分"结构性访存受限"和"batch 太小导致权重搬运被摊薄不足"，用 255 秒内 8 个连续
msprof 采样窗口对齐 token 吞吐：

| 窗口 | mac | mte2 | tokens/30s |
|---|---:|---:|---:|
| 0 | 0.104 | 0.570 | 740 |
| 1 | 0.125 | 0.608 | 6,798 |
| 2 | 0.144 | 0.631 | 2,670 |
| 3 | 0.124 | 0.574 | 2,213 |
| 4 | 0.117 | 0.533 | 9,623 |
| 5 | 0.101 | 0.572 | 5,862 |
| 6 | 0.131 | 0.571 | 416 |
| 7 | 0.118 | 0.526 | 4,973 |

吞吐相差 **23 倍**，`mac` 只在 0.10–0.14 之间、`mte2` 只在 0.53–0.63 之间，
**两者与负载无关**。结论有两条：

1. **"batch 太小"被排除**——如果权重搬运靠大 batch 摊薄，高吞吐窗口的 `mac` 应该明显上升，
   实测没有（变化 +0.004）。
2. 更关键的是：**连最忙的 pipe（mte2 0.57）也只跑了一半**。没有任何一个 pipe 接近饱和，
   说明设备大量时间处在 kernel 之间的间隙里，而不是"某个 pipe 堵住了"。

所以最终判断是：**算子被切得太小，单次工作量不足以填满任何 pipe，设备在间隙中空转**；
"访存受限"只是表现形式之一（mte2 是相对最忙的那个）。

要再往下定位到"间隙有多长、卡在哪个算子"，需要 op 级时间线（msprof app profiling），
它要求重启业务进程并用 msprof 接管，属于需要授权的范围。

### 主机侧最后一个可测面：任务提交与门铃

驱动层 kprobe 还能给出提交路径的真实速率（120 秒窗口）：

| 指标 | 处理器 | 速率 |
|---|---|---:|
| `npu_task_submit_total` | `trs_ioctl` | **37,818 /s** |
| `npu_task_doorbell_total` | `devdrv_set_sq_doorbell` | 5,529 /s |
| `npu_task_doorbell_total` | `devdrv_msg_ring_doorbell` | 4,273 /s |
| `npu_task_done_total` | `devdrv_dma_done_task` | **641 /s** |

两件事要说清楚：

1. **提交确实很密**：37.8k 次 ioctl 提交/秒、9.8k 次门铃/秒。按 24k kernel launch/s 算，
   平均每个门铃带走约 2.4 个 kernel —— 批处理在驱动程序层是**有效的**，问题不在这里。
2. **`npu_task_done_total` 不能当作"计算完成数"用**：它只挂在 `devdrv_dma_done_task` 上，
   统计的是 DMA 完成中断，不覆盖计算任务。所以从主机侧**无法**算出设备队列的排空速度，
   也就无法直接测出"kernel 间隙"有多长。

这不是工具没做，而是主机侧可观测面的边界：提交路径看得见，**计算任务的完成时间线只有设备侧
（msprof op 级）能给**。把这条边界写清楚，比勉强用一个语义不符的计数器去推断更有价值。

### 定位过程中修掉的三个工具盲区

这类结论起初是**看不见**的，因为采集侧有三层静默缺口：

| 盲区 | 表现 | 修复 |
|---|---|---|
| 库匹配漏了 `libacl_rt.so` | CANN 9.2 把 `aclrt*` 实现放这个库，`libascendcl.so` 只是同名再导出；探针挂在从不被调用的副本上 | `libraryMarkers` 与 `library_globs` 补上 |
| 同一符号只挂第一个导出库 | 命中与否取决于排序，失败还是静默的 | 所有导出库都挂，并打印重名警告 |
| profile 的 `symbol_overrides` 是白名单 | 只加 `supportedFunctions` 不加白名单 = 完全不挂 | 补 `aclrtLaunchKernelWithHostArgs`、`rtsLaunchKernelWithHostArgs`、`aclmdlRIExecuteAsync`、`rtModelExecute` |

还发现采样本身会掩盖规模：`submit` 探针是 `sample_rate 64` + `min_duration_us 500`，
**215 万次调用只留下 2 条 span**。因此每次 run 额外输出 `probe_stats.json`，记录每个
函数的真实 `entries / emitted / filtered`，让"没看到"和"没发生"能够区分。

### 现在能自动报出的结论

```
[launch_storm] conf=0.75 提交路径 21187 次/秒（aclrtLaunchKernelWithHostArgs 共 1882751 次 / 89s），
              而采样后仅保留 3 条 span：设备被海量小任务填满，单次任务的有效计算很小，
              算力利用率因此上不去
[handle_churn] conf=0.60 执行资源创建/销毁 510 次/秒（45360 次 / 89s，其中新建 stream 864 次）
[device_pipes_underutilized] conf=0.50 最忙的 pipe 也只有 64%（cube mte2）：没有任何 pipe 接近饱和，
              设备在 kernel 间隙空转
```

`device_pipes_underutilized` 会同时给出三条反证（采样低估、小 batch、需要 op 级时间线），
避免把"最忙的 pipe"误读成"瓶颈 pipe"。

报告侧同步做了适配，新增四个区块：

| 区块 | 内容 | 为什么必须有 |
|---|---|---|
| **判定** | diagnose 的结论 + 证据 + 反证 | 之前报告只有图、没有结论，读者要自己猜 |
| **提交路径** | `probe_stats` 的真函数调用次数与速率 | span 有 1/64 采样，条数不能当调用次数 |
| **AI Core 逐核（msprof）** | 每核 mac/mte2/icache/vector 曲线 | 否则设备侧指标会被静默丢弃（没有匹配的区块规则） |
| **平台版本** | driver/firmware/ascendhal/kernel | 跨版本数据不可比，需随报告留证 |

### 待验证的优化（需要重启服务，尚未执行）

已用数据排除的：MTP 接受率（71.5%，正常）、KV offload 带宽（8.35 GB/60s，非瓶颈）、
硬件错误（8 卡 ECC/PCIe/HCCS 全 0）。

仍待验证的：

已用数据排除的（不必再试）：MTP 接受率（71.5%）、KV offload 带宽（8.35 GB/60s）、
硬件错误（8 卡全 0）、**batch 过小**（吞吐差 23 倍时 mac/mte2 不变）、host 提交饱和（<1 核）。

仍待验证的：

| 假设 | 调整 | 预期观察 |
|---|---|---|
| 算子粒度过小，kernel 间有空隙 | 需要 **op 级时间线**（msprof app profiling，要求重启并由 msprof 接管进程） | 能看到算子间隔与各算子实际耗时 |
| 提交虽密但每批太小 | 对比 `npu_task_doorbell_total` 与 `npu_task_submit_total` 的比值（当前约 1:3.9）是否可提高 | 门铃/提交比值上升说明驱动层批处理更有效 |
| 图未复用导致逐 kernel 下发 | 确认 `--graph full` 的图命中率 | launch/token 下降 |
| AIV 承担通信展开（`HCCL_OP_EXPANSION_MODE=AIV`） | 对比该变量 | 向量核 `memory_bound` 下降 |
| 批处理过小 | 提高并发 batch（`--max-active-requests` 已有 64，实际 30 左右） | launch/token 下降、tok/s 上升 |
| 集合通信过密 | 合并 AllGather 或增大 batch | `HcclAllGather` 次数/token 下降 |

验证需要重启服务，具体步骤、前置检查与回滚见
[`docs/RUNBOOK-orinfer-profiling.md`](docs/RUNBOOK-orinfer-profiling.md)（含 msprof op 级 profiling 方案）。

验证方式已经工具化，不需要手写对比脚本：

```bash
# 两次 run 各自的 probe_stats.json + manifest.json 即可对比，按速率归一
cann-ebpf compare --baseline /tmp/ab-baseline-run --candidate /tmp/ab-mtp-cap8-run \
  --baseline-metrics /tmp/ab-baseline-met --candidate-metrics /tmp/ab-mtp-cap8-met
```

输出 `launch/s`、`collective/s`、`memcpy/s`、`handle churn/s`、`tokens/s`、`launches per token`
的基线与候选倍率。之所以按速率而不是计数比较：两次 run 的时长几乎不会相同，
直接比 entries 会把"跑得久"误读成"做得更多"。

还有一层陷阱：`launches per token` 是除以 token 速率的派生量，两次 run 负载不同时不可直接比。
实测同一配置下 60 vs 154 tok/s 的两个窗口，该值从 456 变到 80 —— 差异来自负载而不是效率。
所以 `compare` 在两边 token 速率相差超过 0.8–1.25 倍时会打印提醒，避免把负载差异当成配置优劣。

单变量改配置并重启的剧本在 `scripts/ab-orinfer.sh`，它带三道闸（`--yes`、
`AB_AUTHORIZED=1`、交互确认），未授权时直接拒绝执行；执行完会自动恢复
`start-orinfer.sh` 并重启回基线。


## 安全与权限

- 所有 attach/sample/report 都是只读；不会修改目标进程内存、不写目标配置
- 需要 root 或对应 CAP（BPF、perf_event 等）
- `report` 离线运行，不联网
- `sweep` 会发请求，必须在允许压测的环境执行

## 开发

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go build ./...
gofmt -l ./cmd ./internal
```

## 发布（GitHub Actions）

`.github/workflows/release.yml` 在 push `v*` tag 时自动：

1. `go test ./...`
2. 构建 `linux/arm64` 二进制
3. 生成 `SHA256SUMS.txt`
4. 上传 artifact
5. 创建 GitHub Release

手动触发：Actions → `release` → Run workflow，可从 artifact 下载二进制。

发布一个版本：

```bash
git tag v0.7.0
git push origin v0.7.0
```

下载后直接执行：

```bash
chmod +x cann-ebpf-linux-arm64
./cann-ebpf-linux-arm64 version
```

## 文档

- [docs/USAGE.md](docs/USAGE.md)：完整操作手册
- [docs/STACKS-FLAMEGRAPH.md](docs/STACKS-FLAMEGRAPH.md)：内核栈火焰图采集与报告
- [docs/DIAGNOSE.md](docs/DIAGNOSE.md)：诊断输出说明
- [docs/METRICS-CATALOG.md](docs/METRICS-CATALOG.md)：指标目录

## 版本状态

覆盖 host span、off-CPU、硬件与系统指标、HBM 扩展、离线报告和压测客户端。
