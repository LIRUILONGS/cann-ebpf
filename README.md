# cann-ebpf

面向昇腾（Ascend）推理服务的 **eBPF 可观测性工具**：一次采集，出一份能拷走的离线报告。

它回答四个问题：**调用慢在哪一层**、**线程在跑还是在等**、**卡和链路健康吗**、**机器是什么配置**。
全部是只读操作：uprobe 只插桩目标进程的函数入口/出口，不改配置、不重启服务。

---

## 1. 能做什么

| 类别 | 能力 | 采集方式 | 典型命令 |
|---|---|---|---|
| host 调用 | CANN/ACL/HCCL/rts* 每次调用与耗时 | 用户态 uprobe | `attach` |
| 阻塞与调度 | off-CPU、futex 等待 | tracepoint | `attach --blocking on` |
| 提交路径 | 调用计数、memcpy 方向、门铃/提交比 | probe 计数 + span 参数 + 驱动计数 | `attach` / `report --groups submit` |
| 内核栈 | 火焰图（按采样数） | perf_event | `stacks` |
| 设备与链路 | 利用率/频率/HBM/温度/功耗/ECC/PCIe/HCCS | DCMI / npu-smi | `sample` / `attach --metrics on` |
| 驱动层 | ioctl、HDC、门铃、DMA/IOVA | kprobe + tracepoint | `attach --metrics-driver` |
| 内存 / 网络 | memcpy 尺寸、IOVA 路径、TCP 重传 | eBPF | `attach --metrics-memory --metrics-network` |
| 进程 / 主机 | CPU、RSS、PSI、磁盘、网络、Prometheus | procfs / sysfs / HTTP | `sample` |
| 算子级 | 逐算子次数/耗时/占比 | msprof trace（离线解析） | `ops` |
| 机器基线 | 整机拓扑与部件清单 | sysfs / DMI / npu-smi | `baseline` |

采集面分三层，权限要求不同：**uprobe**（root/CAP_SYS_ADMIN）、**内核 eBPF**（root/CAP_BPF）、
**外部工具**（npu-smi/msprof/procfs）。详见 [docs/COMMANDS.md](docs/COMMANDS.md#采集方式与权限)。

## 2. 安装

```bash
install -m 0755 cann-ebpf-linux-arm64 /usr/local/bin/cann-ebpf
mkdir -p /opt/cann-ebpf/profiles
cp profiles/*.yaml /opt/cann-ebpf/profiles/

cann-ebpf version
cann-ebpf preflight --json          # 内核 / BTF / BPF 权限 / 依赖自检
```

二进制会在 `./profiles`、`/opt/cann-ebpf/profiles`、`/etc/cann-ebpf/profiles` 依次找 profile。

## 3. 三条常用命令

```bash
PID=$(cann-ebpf pids --profile orinfer --json | sed -n 's/.*"pids":\[\([0-9]*\)\].*/\1/p')

# ① 全量 HTML：span + 全部指标 + 内核栈
cann-ebpf attach --profile orinfer --pid "$PID" --duration 10m --output runs/full \
  --metrics on --metrics-system --metrics-proc --metrics-driver --metrics-memory \
  --metrics-network --metrics-hccs --blocking on --hardware on
cann-ebpf stacks --pid "$PID" --duration 10m --freq 99 --out runs/full/stacks
cann-ebpf report --input runs/full --metrics runs/full/metrics.jsonl \
  --stacks runs/full/stacks --format html --out runs/full/report.html

# ② 全量 Markdown（同一份数据）
cann-ebpf report --input runs/full --metrics runs/full/metrics.jsonl \
  --stacks runs/full/stacks --format md --out runs/full/report.md

# ③ 只采观测数据（不挂 uprobe）
cann-ebpf sample --out runs/metrics --duration 10m --interval 5s \
  --npu-smi --npu-smi-ext --hccs --system --pid "$PID" \
  --memory --network --driver --prometheus http://127.0.0.1:8000/metrics
```

## 4. 报告：一个分组一份报告

图多了以后按**「回答什么问题」**分成 9 组。`chapters` 一条命令出 9 份独立报告 + 目录页：

```bash
cann-ebpf chapters --input runs/full --metrics runs/full/metrics.jsonl \
  --stacks runs/full/stacks --out runs/full/chapters
```

| 分组 | 回答什么问题 | 截图 |
|---|---|---|
| `verdicts` 判定与证据 | 结论是什么、依据哪些数值 | ![verdicts](docs/assets/report-groups/verdicts.png) |
| `host` 主机侧 CANN 调用 | 哪一层慢、慢多少 | ![host](docs/assets/report-groups/host.png) |
| `blocking` 阻塞与调度 | 在跑还是在等、等锁还是等别的 | ![blocking](docs/assets/report-groups/blocking.png) |
| `submit` 提交路径 | 调了多少次、数据往哪流、驱动放大多少 | ![submit](docs/assets/report-groups/submit.png) |
| `stacks` 内核栈 | CPU 卡在内核哪条路径 | ![stacks](docs/assets/report-groups/stacks.png) |
| `device` 设备与链路 | 卡健康吗、8 卡链路通不通 | ![device](docs/assets/report-groups/device.png) |
| `driver` 驱动层 | 命令在驱动里排了多久 | ![driver](docs/assets/report-groups/driver.png) |
| `memnet` 内存与网络 | 内存搬运与网络栈是不是瓶颈 | ![memnet](docs/assets/report-groups/memnet.png) |
| `runtime` 进程与主机 | host 资源紧不紧、推理端排队吗 | ![runtime](docs/assets/report-groups/runtime.png) |

另外两组由独立命令产出：`ops`（算子级，需 msprof trace）与 `baseline`（机器基线）。

```bash
cann-ebpf report --list-groups                         # 看分组清单
cann-ebpf report --groups device,driver --out dd.html  # 只出某几组
cann-ebpf report --groups all --format html,md,pdf     # 支持 html / md / pdf
```

## 5. 实战 Demo

数据：单卡节点上一次 **10 分钟**采集，8 卡在跑推理服务。

| 项 | 值 |
|---|---|
| span 数 | **1,063,565** |
| spans.jsonl | 619 MB |
| metrics.jsonl | 4.1 GB |
| 原始目录 | 4.8 GB |
| 完整 HTML 报告 | **30 MB**（单文件、离线可读） |
| 分组报告 | 9 份 HTML + 9 份 Markdown + 目录页 |

```bash
cann-ebpf report --input runs/full1 --metrics runs/full1/metrics.jsonl \
  --format html --out runs/full1/report.html
# report out=runs/full1/report.html formats=html spans=1063565 metrics_series=1024 bytes=30061639

cann-ebpf chapters --input runs/full1 --metrics runs/full1/metrics.jsonl \
  --out runs/full1/chapters
```

目录页截图（每份报告都能单独打开）：

![分组目录](docs/assets/report-groups/index.png)

## 6. 机器基线

```bash
cann-ebpf baseline --format json,md,html --dmi --out runs/baseline
# baseline cards=8 unavailable=2 redacted=true bytes=144577
```

产出整机拓扑（NUMA × CPU/内存 × NPU/网卡 × HCCS 连线）与部件清单；序列号与 MAC 默认脱敏。

## 7. 实测基线（2026-12-03）

一次完整的现场交付记录，便于复现与对比。

### 7.1 环境

| 项 | 值 |
|---|---|
| 机器 | 8 × Ascend 910B2（单机 8 卡），NUMA 8 节点 / 192 核 |
| 系统 | openEuler 22.03 SP1，kernel `5.10.0-136.…aarch64` |
| CANN | 9.2.0（Orinfer 容器）、9.0.1（vLLM 镜像） |
| 驱动 / 固件 | 25.2.1 / 7.7.0.9.220 |
| 推理引擎 A | **Orinfer**，`DeepSeek-V4.1-Flash-1017-Orinfer-A2-W4A8`，`127.0.0.1:8000` |
| 推理引擎 B | **vLLM-Ascend `v0.23.0rc1-nonroot`**，`DeepSeek-V4-Flash-w8a8-mtp`（280 GB），TP=8 + EP，MTP 1 token，1M 上下文，`127.0.0.1:8905` |

### 7.2 测试方法

10 分钟窗口，vLLM 在 **msprof 接管下**启动
（`--task-time=l1 --aic-mode=task-based --aic-metrics=PipeUtilization`），
并发 4 路短请求持续压测，同时 `attach` + `stacks` 采集。

### 7.3 结果

| 项 | 值 |
|---|---|
| 采集窗口 | 599.7 s |
| metrics.jsonl | 189 MB / **1,024 条序列** |
| 指标来源 | `system` 674、`driver-ebpf` 138、`memnet-ebpf` 109、`npu-smi` 88、`net-ebpf` 15 |
| HTML 报告 | 11.8 MB（单文件离线） |
| 算子级 | **27,684,299 个事件 / 478 s 窗口**（8 个 trace 文件，离线导出后解析） |
| host span | **0**（uprobe 未匹配到该镜像的 CANN 9.0.1 库布局） |

![V4 十分钟报告](docs/assets/v4/report-top.png)

算子级 Top（478 s 窗口，8 个 trace 合并）：

| 算子 | 次数 | 累计耗时 | 占比 |
|---|---:|---:|---:|
| `AscendCL@aclrtMemcpy` | 978,320 | 154.2 s | 2.09% |
| `EVENT_WAIT` | 110,820 | 144.3 s | 1.95% |
| `AscendCL@aclopCompileAndExecute` | 2,632 | 77.4 s | 1.05% |
| `AscendCL@opCompile` | 2,632 | 77.1 s | 1.04% |
| `AivKernel` / `Communication` | 41,7xx | 45.3 s | 0.61% |

> `Free`（86.7%）是 msprof 自己插入的区间标记，不是算子，读数时要先排除。

![V4 算子级报告](docs/assets/v4/ops-report.png)

### 7.4 图表覆盖对比

同一次交付里，有 host span 的 run 与本次 V4 run 的差别，按分组列清楚：

| 分组 | 需要什么 | 本次 V4 | 有 span 的 run |
|---|---|---|---|
| `verdicts` 判定与证据 | spans + probe_stats | ✗ | ✓ |
| `host` 主机侧调用 | uprobe spans | ✗ | ✓ |
| `blocking` 阻塞 | off-CPU tracepoint | ✗ | ✓ |
| `submit` 提交路径 | probe_stats + span 参数 | ✗ | ✓ |
| `stacks` 内核栈 | perf_event | ✗ | ✓ |
| `device` 设备与链路 | metrics | ✓ | ✓ |
| `driver` 驱动层 | metrics | ✓ | ✓ |
| `memnet` 内存与网络 | metrics | ✓ | ✓ |
| `runtime` 进程与主机 | metrics | ✓ | ✓ |
| `ops` 算子级 | msprof trace | ✓（离线导出） | ✓ |

覆盖 5/10。缺的 5 组全部依赖 **host span**——那次 attach 传了单个 frontend PID，
worker 进程没挂上，所以不是图表丢了，而是上游没有数据。

### 7.5 两个已修的问题

1. **`--msprof-trace` 之前根本没生效**：参数进了 `Options`，但 `Build`/`BuildWithMetrics`
   两条构建路径都没调用 `loadOpsTrace`，`ops_trace` 永远是 nil。已补上，两条路径都有 hook。
2. **msprof 导出可以离线补做**：`docker stop` 会杀在导出前，但原始数据还在；
   `msprof --export=on --output=<raw> --summary-format=json` 能补出 8 个 trace，无需重开窗口。

### 7.6 仍未解决的

- **uprobe 只挂了 frontend**：正确做法是 `--all`（`all_matching` 覆盖 8 个 worker），
  这次用错了参数，导致 span/blocking/submit/verdicts 全部缺失，且**不可事后补**。

### 7.7 未在本版修复的其它问题


1. **uprobe 库发现依赖 CANN 9.2 路径布局**。vLLM 镜像的库在
   `/usr/local/Ascend/cann-9.0.1/…`，profile 里的路径解析没命中，于是
   `probe_stats.rows = []`、span 为 0；指标采集不受影响。
2. **msprof 的导出可以离线补做**。`docker stop` 会在 msprof 完成导出前杀掉进程树，
   但原始数据仍在盘上；用一次性容器执行
   `msprof --export=on --output=<raw dir> --summary-format=json`
   即可把 `PROF_*/` 转成 `mindstudio_profiler_output/msprof_*.json`，**不需要重开窗口**。
   本次就是这样把 8 个 trace（每个约 1 GB）补出来的。

## 8. 文档

- [docs/COMMANDS.md](docs/COMMANDS.md)：18 个命令、参数、采集方式与权限、已知限制
- [docs/OBSERVATION-CATEGORIES.md](docs/OBSERVATION-CATEGORIES.md)：9 个分组的口径与导出方式
- [docs/MSPROF-COLLECT.md](docs/MSPROF-COLLECT.md)：算子级数据怎么用 msprof 采一次
- [docs/BASELINE.md](docs/BASELINE.md)：基线字段与真机验证
- [docs/STACKS-FLAMEGRAPH.md](docs/STACKS-FLAMEGRAPH.md)：内核栈与火焰图
- [docs/KNOWN-LIMITS.md](docs/KNOWN-LIMITS.md)：已知限制与技术债（含换内核的 CO-RE 验收步骤）
- [docs/OBSERVABILITY-FRAMEWORK.md](docs/OBSERVABILITY-FRAMEWORK.md)：观测框架与判定阈值

## 9. 已知边界

- **采样不等于计数**：span 走 ring buffer 会丢；调用次数只认 `probe_stats.json` 的 entries。
- **host 耗时不是算子耗时**：uprobe 只看到 API 进出，不含 AI Core 执行。
- **缺失不补零**：没有数据显示「不可用」并给原因，不画空图。
- **算子级不能热采**：msprof 必须接管进程启动，需要维护窗口。
- 其余限制见 [docs/KNOWN-LIMITS.md](docs/KNOWN-LIMITS.md)（CO-RE 缺口、msprof 不能热采、容量模型口径、模板单体风险）。
