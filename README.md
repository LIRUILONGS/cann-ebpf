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
| DCMI 扩展指标 | `cann-ebpf sample --dcmi-ext` | DCMI 直读 AIVector/AICPU/CtrlCPU/NPU、频率、HBM 温度、ECC、电压、PCIe、health error（10s 周期）；**依赖 `dcmi_probe`，缺了会跳过该源并 `WARN`** |
| HCCS 被动计数 | `cann-ebpf sample --hccs` | 逐 lane 的 tx/rx bytes/packets、retry、error、link speed（30s 周期，不执行 hccs-bw） |
| NPU 驱动层指标 | `cann-ebpf sample --driver --pid <pid>` | ioctl、DMA/IOVA、HDC、SVM/XSMEM、任务提交；内核 eBPF（kprobe + tracepoint），需 root；无符号时显式 unavailable |
| 内存 / IOMMU 指标 | `cann-ebpf sample --memory --pid <pid>` | memcpy 尺寸分布、IOVA 分配/释放路径、rcache 命中；内核 eBPF，需 root |
| 网络指标 | `cann-ebpf sample --network --pid <pid>` | tcp send/recv、重传、丢包、dev_queue_xmit；内核 eBPF，需 root |
| **内核栈火焰图** | `cann-ebpf stacks` | 对目标 host 进程做 99Hz 内核栈采样，输出 `stacks.folded` |
| **跨 run 语义 profile** | `cann-ebpf profile` | 只读，把单/多 run 折叠成 summary/folded/pprof/json，并支持 `profile diff` 跨 run 差分 |
| 进程/cgroup/system 指标 | `cann-ebpf sample` | procfs、cgroup v2、主机系统 |
| Prometheus 指标 | `cann-ebpf sample --prometheus ...` | vLLM/Orinfer 等 endpoint |
| 离线报告 | `cann-ebpf report` | 只读，生成单文件 HTML |
| host-only 诊断 | `cann-ebpf diagnose` | 只读，JSON/Markdown |

> `sample` 只是**不在目标进程里插 uprobe**，它的 `--driver/--memory/--network` 仍然加载内核
> eBPF 程序（kprobe + tracepoint），权限要求与 `attach --metrics-*` 相同。三种采集面
> （uprobe / 内核 eBPF / 外部工具）的边界见
> [docs/COMMANDS.md](docs/COMMANDS.md#采集方式与权限)。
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

### 2. 安装（装一次，之后直接用 `cann-ebpf`）

只把二进制拷过去是不够的：`--profiles-dir` 默认是 `profiles`，装到 `/usr/local/bin`
后其它目录下找不到 profile 会报错。把二进制和 profiles 一起装上：

```bash
# 重新编译 eBPF 对象（改了 .c 才需要）
sh scripts/build-bpf.sh

install -m 0755 cann-ebpf-linux-arm64 /usr/local/bin/cann-ebpf
mkdir -p /opt/cann-ebpf/profiles
cp profiles/*.yaml /opt/cann-ebpf/profiles/

cann-ebpf version
cann-ebpf pids --profile orinfer --json     # 在任意目录都能跑
```

二进制会依次在 `./profiles`、`/opt/cann-ebpf/profiles`、`/etc/cann-ebpf/profiles`、
`/usr/local/share/cann-ebpf/profiles` 找 profile，所以 `cann-ebpf` 不必待在某个目录里。

目标机需要 root 或对应 CAP/内核选项，具体见 [docs/USAGE.md](docs/USAGE.md)。

### 3. 环境检查

```bash
./cann-ebpf-linux-arm64 preflight
```

### 4. 发现目标

```bash
./cann-ebpf-linux-arm64 discover --profile vllm-ascend --profiles-dir profiles --dry-run
```

### 5. 采 host span + 指标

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

### 6. 生成报告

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

### 三条全量命令

日常只需要这三条：一条出 HTML、一条出 Markdown、一条只采指标。全部在
<TARGET_HOST>（8×910B2，openEuler aarch64）上实测过。

```bash
# 0) 先取目标 PID：全量采集要显式 PID
PID=$(cann-ebpf pids --profile orinfer --json | sed -n 's/.*"pids":\[\([0-9]*\)\].*/\1/p')

# 1) 全量 HTML：采 span + 全部指标 + 内核栈，再渲染成一个离线 HTML
cann-ebpf attach --profile orinfer --pid "$PID" --duration 10m --output runs/full \
  --metrics on --metrics-system --metrics-proc --metrics-driver --metrics-memory \
  --metrics-network --metrics-hccs --blocking on --hardware on

# attach 采不到内核栈：火焰图由 stacks 单独采样（perf_event），必须并进 report
cann-ebpf stacks --pid "$PID" --duration 10m --freq 99 --out runs/full/stacks

cann-ebpf report --input runs/full --metrics runs/full/metrics.jsonl \
  --stacks runs/full/stacks --format html --out runs/full/report.html

# 2) 全量 Markdown：同一份数据，纯文本 + 终端字符图（趋势 sparkline、占比条）
cann-ebpf report --input runs/full --metrics runs/full/metrics.jsonl \
  --stacks runs/full/stacks --format md --out runs/full/report.md

# 3) 只采观测数据：不挂 uprobe，只落 metrics.jsonl
cann-ebpf sample --out runs/metrics --duration 10m --interval 5s \
  --npu-smi --npu-smi-ext --hccs --system --pid "$PID" \
  --memory --network --driver --prometheus http://127.0.0.1:8000/metrics
```

三点需要注意：

- **`--pid` 要显式给**。`attach` 支持 `--pid auto`，但 `report-once` 不支持；
  `attach-tracefs` 会按 profile 校验 PID，`orinfer` 进程在 `vllm-ascend` profile 里是被排除的，
  所以要么 `--profile orinfer`，要么直接给 PID。
- **火焰图要单独采**。`attach` 只做 uprobe，不采内核栈；`stacks` 用 perf_event 独立采样，
  产物是 `stacks.folded`，`report` 必须带 `--stacks` 才会画出火焰图，否则报告里是
  `flamegraph=none`。
- **`--metrics-dcmi-ext` / `--dcmi-ext` 需要 `dcmi_probe`**。机器上没有时加了这个参数会**中止采集**
  （报 `dcmi_probe not found in PATH`），所以上面的全量命令没有包含它；装了再加。
- **`ops` 吃 msprof 的 trace**（`mindstudio_profiler_output/msprof_*.json`，顶层数组，
  键序 `name,pid,tid,ts`，`ts` 为字符串，时长在 `dur`，单位靠 `--dur-unit us`）。
  trace 里混着 `ph":"M"` 元数据与 `ph":"C"` 计数器，会被跳过并计数：
  ```bash
  cann-ebpf ops --dur-unit us --tokens 128 --html ops.html msprof_*.json
  # trace: 1 file(s), events: 129365, window: 0.214s, skipped: 32312 metadata/counter records
  ```
  算子级数据**不能实时采**（msprof 不支持动态挂载，必须接管启动），完整操作手册见
  [docs/MSPROF-COLLECT.md](docs/MSPROF-COLLECT.md)。

实测产物量级（20 秒采集，8 卡在跑推理）：`spans.jsonl` 28 MB / 46,413 条，
`metrics.jsonl` 22.7 MB / 1,024 条序列，`stacks.folded` 43 KB（972 采样 / 184 唯一栈），
HTML 6.7 MB，Markdown 111 KB。

## 机器基线（`baseline`）

`report` 回答「这次跑出了什么」，`baseline` 回答「这台机器是什么」。它扫描一次静态清单，
可以单独出报告，不需要先采集。

```bash
# 只出 JSON（默认脱敏）
cann-ebpf baseline

# 同时出 JSON / Markdown / HTML，并允许 dmidecode 补内存条明细
cann-ebpf baseline --out runs/host-a --format json,md,html --dmi
```

输出一行摘要：

```
baseline out=runs/host-a.json,runs/host-a.md,runs/host-a.html cards=8 unavailable=2 redacted=true bytes=140099
```

采集内容：

| 分区 | 内容 | 来源 |
|---|---|---|
| `host` | 主机名、OS、内核、架构、整机型号/主板/BIOS、uptime | `/etc/os-release`、`/proc`、DMI |
| `cpu` | 型号、socket/core/thread、NUMA 布局、频率、各级缓存 | `/proc/cpuinfo`、`/sys/devices/system/cpu` |
| `memory` | 总量/可用/swap；`--dmi` 时补内存条型号与序列号 | `/proc/meminfo`、`dmidecode` |
| `pci` | 设备清单，标出 NPU / 网卡 / 存储 | `/sys/bus/pci/devices` |
| `net` | 物理网卡：驱动、速率、MTU、NUMA、是否 RDMA | `/sys/class/net`、`/sys/class/infiniband` |
| `disk` | 块设备型号、容量、是否 SSD、挂载点 | `/sys/block`、`/proc/mounts` |
| `npu` | 8 卡的型号、健康、Bus ID、固件、HBM 用量、NUMA 归属、HCCS 拓扑 | `npu-smi info` / `-t board` / `-t topo` |
| `cann` | toolkit / 驱动 / 固件版本 | `version.cfg`、`driver/version.info`、`firmware/version.info` |

报告里的**整机拓扑图**按 NUMA 域排版：每个面板是一个 NUMA 节点，标出 CPU 区间与内存，
面板内是归属该节点的 NPU 卡和物理网卡，卡与卡之间画 HCCS 连线（虚线表示 npu-smi 报告无链路）。
一眼能看出「哪张卡挂在哪个 NUMA、和谁互联、网卡是否同域」。

![机器基线报告](docs/assets/baseline/baseline-topology.png)

两个约定：

- **采集不到就写 `unavailable` 并给原因，绝不填默认值**。`numa_node` 用指针表示，
  `null`（未知）和 `0`（真实节点 0）是两回事。
- **默认脱敏**：MAC 与内存条序列号打码，`--no-redact` 才输出原文。

完整字段说明、边界与真机验证记录见 [docs/BASELINE.md](docs/BASELINE.md)。

## 报告里有什么

| 视图 | 状态 | 前提 |
|---|---|---|
| `load_latency` 负载-延迟 | 可用 | 需要 `sweep.json` |
| `critical_path` 关键路径瀑布 | 可用 | host span + batch/request/trace 上下文；有 device 证据时置信度更高 |
| `summed_delay` Summed Delay vs Critical Path | 可用 | 由 critical_path 派生 |
| `slack_cdf` Slack CDF | 可用 | 由 critical_path 派生；节点数 ≥30 |
| `off_cpu` 阻塞 | 可用 | host span |
| `operator_treemap` 算子占比 | 可用 | host span |
| `roofline` Roofline | 可用 | 需要 `ops.jsonl`（per-op FLOPs/bytes）+ 显式峰值 |
| `ab_diff` A/B 差分 | 可用 | 需要 `--ab-a` / `--ab-b` 两次同 workload 完整 run |
| `change_point` 变化点 | 可用 | 需要 `metrics.jsonl`（≥5 分钟序列）；`events.jsonl` 仅作注释 |
| `service_topology` 服务拓扑 | 可用 | host span；有 `otel.jsonl` 时 scope=end_to_end |
| 内核栈火焰图 | 可用 | 需要 `cann-ebpf stacks` 的 `stacks.folded` |

十视图在报告里独立成 `s-views` 分区（`--groups views` 单独导出），共用
`available / reason / source / confidence` 契约：缺少对应证据时显示 unavailable 及原因，不画空图、不补造数据。

另外有：

- host 时间线、延迟热图、函数排行、尾延迟 cohort
- metrics 小图：CPU/内存/NPU/HBM/ECC/PCIe、Prometheus 指标
- `metrics` 默认最多嵌入 256 个 series；超过会截断

`cann-ebpf report` 产出的是和站点报告页同款的单文件 HTML：左侧目录、页头运行信息、诊断结论、按来源分组的图表卡，每张图下面能展开「指标说明」。

真实 10 分钟采集（424,737 host spans / 610.2 s / 15 个 CANN 函数 / 8 × 910B2 / 61,053 内核栈样本）：

[![完整报告长图：页头 → 结论 → host 调用 → 设备与链路 → 进程/主机/推理 → 驱动 → 内核栈火焰图](docs/images/report-full.jpg)](docs/images/report-full.jpg)

> 上图是整页长截图（1,200 × 15,348，缩自 1,440 宽、95 张图 + 火焰图），按视口逐屏截取后拼接，所以不存在“滚动到一半图还没画完”的空白卡。
>
> 尾部几张 ECC / retry / error 卡片是一条贴着底部的直平线——那是**全 0 的真实数据**（标题与指标说明里都写了“应长期为 0”），不是没画出来。

```bash
cann-ebpf report --input runs/<run> --stacks runs/<run>/stacks --out report.html
```

### 报告分区

| 分区 | 看什么 | 数据来源 | 精度 |
|---|---|---|---|
| 页头 | run id、host、内核、窗口、spans / dropped、目标 PID、卡数 | `manifest.json` + span 汇总 | 精确 |
| 结论 | diagnose 判定与证据（如 `launch_storm`、`memcpy_dominated`） | 探针计数 + 采样 | 判定，非定论 |
| host 调用 | 分位带、延迟散点、时间×函数热力图、延迟热图、次秒相位、尾 cohort、off-CPU、线程泳道、耗时 treemap | uprobe（ACL/HCCL） | entry/exit 精确 |
| 十视图 | 关键路径瀑布、Summed Delay、Slack CDF、Roofline、A/B 差分、变化点；另有负载-延迟、off-CPU、算子 treemap、服务拓扑 | spans + 可选 `ops.jsonl`/`events.jsonl`/`metrics.jsonl`/`sweep.json` | 有证据才 available |
| 设备与链路 | DCMI 利用率/频率/HBM/温度/功耗/ECC/PCIe；HCCS 速率/流量/错误 | DCMI 固件、npu-smi | 周期快照 |
| 进程 / 主机 / 推理 | procfs 账本、PSI 压力、磁盘网络、Orinfer `/metrics` | procfs、sysfs、Prometheus | 周期采样 |
| 驱动 | ioctl / HDC / 任务门铃 / DMA-IOVA 的调用量与分位延迟 | kprobe | counter + 采样 |
| 内核栈 | 按样本数堆叠的火焰图，可点选放大 | perf_event 99 Hz | 采样命中 |

每张图下都有「指标说明」：它测什么、怎么看、哪里不能信。缺数据的卡片直接不出现，不画空图。

### 按类别导出

图多了之后不必每次打开整份报告。报告的分区归成 10 个类别，可以只导其中几类，或者一类一个文件：

```bash
# 1) 看观测项列表（也可以导成文件：--groups-out groups.md，格式 md|json|csv）
cann-ebpf report --list-groups
cann-ebpf report --list-groups --groups-format csv --groups-out groups.csv

# 2) 单组导出：只导「设备与链路」
cann-ebpf report --input runs/<run> --metrics runs/<run>/metrics.jsonl \
  --groups device --out device.html

# 3) 多组导出：设备 + 驱动
cann-ebpf report --input runs/<run> --metrics runs/<run>/metrics.jsonl \
  --groups device,driver --out device-driver.html

# 4) 批量导出：一条命令，每个分类一份报告 + index.html
cann-ebpf chapters --input runs/<run> --metrics runs/<run>/metrics.jsonl \
  --stacks runs/<run>/stacks --out runs/<run>/chapters

#    等价写法（chapters 就是它的封装）
cann-ebpf report --input runs/<run> --metrics runs/<run>/metrics.jsonl \
  --stacks runs/<run>/stacks --split runs/<run>/chapters

# 5) 全量导出（不带 --groups / --split 时的默认行为）
cann-ebpf report --input runs/<run> --out report.html
```

`chapters` 的默认输出是每类一份 `html` + 一份 `md`，外加 `index.html` 目录页；没有数据的类别
（例如没给 `--msprof-trace` 时的 `ops`）会明确跳过并打印原因，不生成空册。

**在线看分组报告**（真实 8×910B2 采集，图表可交互）：

[判定与证据](https://liruilongs.github.io/cann-ebpf/report-groups/verdicts.html) ｜ [主机侧 CANN 调用](https://liruilongs.github.io/cann-ebpf/report-groups/host.html) ｜ [阻塞与调度](https://liruilongs.github.io/cann-ebpf/report-groups/blocking.html) ｜ [提交路径](https://liruilongs.github.io/cann-ebpf/report-groups/submit.html) ｜ [内核栈](https://liruilongs.github.io/cann-ebpf/report-groups/stacks.html) ｜ [设备与链路](https://liruilongs.github.io/cann-ebpf/report-groups/device.html) ｜ [驱动层](https://liruilongs.github.io/cann-ebpf/report-groups/driver.html) ｜ [内存与网络](https://liruilongs.github.io/cann-ebpf/report-groups/memnet.html) ｜ [进程与主机](https://liruilongs.github.io/cann-ebpf/report-groups/runtime.html)

目录页：[report-groups](https://liruilongs.github.io/cann-ebpf/report-groups/)

**输出格式**：`--format html`（默认）、`md`、`pdf`，或任意组合如 `--format html,md,pdf`。
Markdown 是纯文本 + 表格，可以直接贴进工单或 PR；PDF 是浏览器把同一份 HTML 打印出来的，
不需要第二套排版。

PDF 同样依赖浏览器（Chrome/Chromium/Edge）。没有浏览器时**不会失败**：其它格式照常产出，
并打印一行 `PDF 生成失败：…`；`--browser <path>` 可指定。批量打印偶发丢文件时会自动重试一次。

**图怎么办**：Markdown 里先放**终端能直接显示的字符图**——指标表有 `趋势` 列（`▁` 最低、`█` 最高
的 sparkline），函数/类别/栈帧/算子表有 `█`/`░` 占比条，等宽字体下就能看形状，不需要任何图片。

整页图片是兜底：热图、火焰图这类二维结构没法用字符表达，加 `--images` 会用 headless
Chrome/Chromium/Edge 把每个导出文档渲染成一张整页 PNG，放在 `assets/` 下由 Markdown 引用：

```bash
cann-ebpf report --input runs/<run> --groups device \
  --format html,md --images --out device.html
# 产物：device.html  device.md  assets/device.png（Markdown 里是 ![..](assets/device.png)）
```

找不到浏览器时**不会失败**：HTML/MD 照常生成，Markdown 末尾写明
`> 图表导出不可用：<原因>`，HTML 里的交互图不受影响。`--browser <path>` 可指定浏览器。

| 类别 | 回答什么问题 | 数据来源 |
|---|---|---|
| `verdicts` | 结论是什么、依据哪些数值 | diagnose 判定 + 探针计数 |
| `host` | 调 CANN 时哪一层慢、慢多少 | uprobe（ACL/HCCL/rts*） |
| `blocking` | 线程在跑还是在等、等锁还是等别的 | sched_switch / futex |
| `submit` | 一次请求调了多少次、数据往哪流、驱动放大多少 | probe_stats + span 参数 + 门铃计数 |
| `stacks` | CPU 卡在内核哪条路径 | perf_event |
| `device` | 卡健康吗、8 卡链路通不通 | DCMI / npu-smi |
| `driver` | 命令在驱动里排了多久 | driver-ebpf |
| `memnet` | 内存搬运与网络栈是不是瓶颈 | mem_net eBPF |
| `runtime` | host 资源紧不紧、推理端排队吗 | procfs / sysfs / Prometheus |
| `ops` / `baseline` | 算子级、机器基线 | 独立命令（`cann-ebpf ops` / `baseline`） |

导出会在 Go 侧丢掉不属于所选类别的重负载（spans、火焰图、其它来源的指标序列），所以
`--groups device` 的产物比完整报告小一个数量级；未选中的章节仍保留在文件里但默认隐藏，
排查时可以直接在 devtools 里取消隐藏。完整分类口径见
[docs/OBSERVATION-CATEGORIES.md](docs/OBSERVATION-CATEGORIES.md)。

## 观测框架

五层，每层都能在代码里找到边界。完整版见 [docs/OBSERVABILITY-FRAMEWORK.md](docs/OBSERVABILITY-FRAMEWORK.md)。

[![观测框架：采集 → 契约 → 视图 → 判定 → 呈现，以及三条不可跨越的边界](docs/images/observability-framework.png)](docs/images/observability-framework.svg)

> 箭头是数据流：一次 run 先落成一组文件（契约），再折成视图，视图只提供形状，结论由「阈值 + 证据」给出，最后渲染成一个能拷走的文件。可编辑的矢量版：[observability-framework.svg](docs/images/observability-framework.svg)。

| 层 | 做什么 | 落在哪 |
|---|---|---|
| ① 采集 | host 调用、阻塞、内核栈、设备、链路、进程/主机、推理端 | uprobe / tracepoint / kprobe / perf_event / DCMI / npu-smi / procfs / Prometheus |
| ② 契约 | 一次 run 落成一组文件，字段固定、可回放 | `spans.jsonl`、`metrics.jsonl`、`stacks.folded`、`device.jsonl`、`probe_stats.json`、`manifest.json` |
| ③ 视图 | 把契约折成一眼能判断形状的图 | 分位带、热图、cohort、off-CPU、treemap、火焰图、指标卡 |
| ④ 判定 | 阈值 + 证据给结论，带置信度 | `internal/diagnose` |
| ⑤ 呈现 | 单文件 HTML，离线可读 | `internal/report`（站点同款模板） |

三条规矩，代码里也是这么写的：

1. **采样不能说成计数**：span 走 ring buffer，会丢会采样；调用次数只认 `probe_stats.json` 的 `entries`。
2. **host 耗时不能当算子耗时**：uprobe 只看到 API 进出，不含 AI Core 执行；没有 device 证据时 treemap 明确标注 `inferred`。
3. **缺失要显式**：每个视图都有 `status.reason`，缺数据就断线、就不出卡片，不补 0。

判定阈值（都写在代码里，报告会连同证据一起打印）：

| 判定 | 条件 | 阈值 |
|---|---|---|
| `host_lock_contention` | off-CPU ≥ 50% 且 futex ≥ 30% | `diagnose.go:879` |
| `host_blocked_non_futex` | off-CPU ≥ 50%，futex < 30% | `diagnose.go:886` |
| `host_cpu_running` | off-CPU < 20% | `diagnose.go:893` |
| `launch_storm` | 最忙 launch 函数 ≥ 5,000 次/秒 | `probestats.go:77` |
| `memcpy_dominated` | memcpy 占 host API 耗时 ≥ 50% | `workload.go:22` |
| `handle_churn` | stream/event 创建销毁 ≥ 50 次/秒 | `workload.go:26` |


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
├── manifest.json      # run 元数据（含 artifacts 的 SHA-256）
├── metrics.jsonl      # 可选指标
├── profile.json       # 可选：attach 自动生成的折叠 profile（默认 auto，--profile-json off 关闭）
└── report.html        # report 生成
```

`profile.json` 是 `cann.profile.v1` 只读派生结果，同时登记为 manifest artifact（`kind=profile_json`），
可用于跨 run 对比/回归门禁；原始 `spans.jsonl`/`device.jsonl` 不受影响。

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

### 验证：op 级时间线（已授权重启后完成）

在 3 并发受控负载下用 msprof 接管启动采集 180 秒（274 请求 / 12,967 tokens / 71.5 tok/s），
解析 4.5 GB trace（20,052,923 条事件）后，此前"设备在 kernel 间隙空转"的推断被量化：

| 事件 | 每 token 次数 | 累计耗时 |
|---|---:|---:|
| `aclrtMemcpyAsync` | **290** | 95.7 s |
| `aclrtGetCurrentContext` | 154 | 5.9 s |
| `aclrtLaunchKernelWithHostArgs` | 84 | 20.1 s |
| `aclrtGetFuncBySymbol` | 76 | 6.3 s |
| `aclrtQueryEventStatus` | 73 | 3.1 s |
| `aclrtRecordEvent` | 53 | 10.8 s |
| `aclrtMemsetAsync` | 8.4 | **50.3 s** |
| `Node@launch`（图节点） | 8.8 | 40.9 s |
| **`Runtime@EventSynchronize`** | 15 | **767.1 s** |

三条结论：

1. **单 token 约 290 次 memcpy、84 次 launch、154 次上下文查询**——计算被切得极碎，
   且 `aclrtGetFuncBySymbol`(76)、`aclmdlRICaptureGetInfo`(44) 是与计算无关的纯 host 开销。
2. **最大单项是"等事件"**：`EventSynchronize` 累计 767 秒，是 279 秒墙钟的 2.75 倍；
   3 并发下 host 线程大部分时间在等设备事件。这与设备侧"所有 pipe ≤0.63"一致——
   设备在等同步，不是在等算力或带宽。
3. **清零比发射更贵**：`aclrtMemsetAsync` 累计 50.3 秒，是 launch（20.1 秒）的 2.5 倍。

因此瓶颈定位为**实现层面的调用密度 + 同步等待**，而不是硬件能力。

**并已排除 KV host offload**：把 `--kv-offload-mib` 从 262144 降到 8192（缩小 32 倍），
同样受控负载下 memcpy/token 只从 768.5 降到 735.2（−4.3%），吞吐 55.7→56.4 tok/s。
数百次 memcpy 来自算子实现的数据准备，不是 offload 换页。

完整数据、复现步骤、失败路径与运维事实见 [`docs/OP-LEVEL-VERIFICATION.md`](docs/OP-LEVEL-VERIFICATION.md)。

> 运维注意：本轮重启期间上游网关 `litellm`（配置 `api_base: http://127.0.0.1:8000/v1`）
> 记录到 `ConnectionRefused`，恢复后**未见新的入站请求**；服务本身健康（`/metrics` 200、原始配置已还原）。
> 若业务需要恢复流量，需要确认上游是否需要重连。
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

- [docs/OBSERVABILITY-FRAMEWORK.md](docs/OBSERVABILITY-FRAMEWORK.md)：观测框架（五层结构、判定阈值、边界清单）
- [scripts/bench-baseline.sh](scripts/bench-baseline.sh)：一次采集出基线（报告 + 诊断 + 可对比的 summary.csv），换引擎前后用同一口径
- [docs/USAGE.md](docs/USAGE.md)：完整操作手册
- [docs/STACKS-FLAMEGRAPH.md](docs/STACKS-FLAMEGRAPH.md)：内核栈火焰图采集与报告
- [docs/PROFILE.md](docs/PROFILE.md)：跨 run 语义 profile（`profile` / `profile diff`）的模型、口径与用法
- [docs/PROFILE-REAL-RUN.md](docs/PROFILE-REAL-RUN.md)：8×910B2 真机验证报告（数字、安全边界、复现命令）
- [docs/ARCHITECTURE-OPTIMIZATION.md](docs/ARCHITECTURE-OPTIMIZATION.md)：读模型/视图分层与 roadmap
- [docs/DIAGNOSE.md](docs/DIAGNOSE.md)：诊断输出说明
- [docs/METRICS-CATALOG.md](docs/METRICS-CATALOG.md)：指标目录
- [docs/MSPROF-COLLECT.md](docs/MSPROF-COLLECT.md)：算子级数据怎么用 msprof 采一次（接管启动、导出、`ops` 出报告）
- [docs/COMMANDS.md](docs/COMMANDS.md)：全部 18 个命令，五组分类 + 采集方式与权限 + 能力矩阵 + 已知限制（`scripts/gen-commands.py` 从 `-h` 生成）
- [docs/OBSERVATION-CATEGORIES.md](docs/OBSERVATION-CATEGORIES.md)：观测分类与按类别导出
- [docs/VIEWS-V2-REPORTS.md](docs/VIEWS-V2-REPORTS.md)：十视图在真机/合成证据上的可用性与截图

## 版本状态

覆盖 host span、off-CPU、硬件与系统指标、HBM 扩展、离线报告和压测客户端。
