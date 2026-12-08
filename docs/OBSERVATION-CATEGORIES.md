# 观测信息分类

日期：2026-12-02
目的：图变多之后，需要一套稳定分类，让「按类别导出」有明确的边界，而不是按页面位置切。

分类原则只有一条：**按「回答什么问题」分，不按数据源分**。同一个源可以同时喂多个类别（例如
`metrics.jsonl` 里的 DCMI 属于「设备与链路」，proc 属于「进程与主机」），因为读者是按问题找图，
不是按采集器找图。

## 1. 十个类别

| ID | 名称 | 回答什么问题 | 采集方式 | 典型图 / 产物 |
|---|---|---|---|---|
| `host` | 主机侧 CANN 调用 | 应用调 CANN 时，哪一层慢、慢多少、什么形状 | uprobe（ACL/HCCL/rts*） | 时间轴、延迟散点、延迟热图、TopN、函数分位带、尾 cohort、CDF、调用计数 |
| `blocking` | 阻塞与调度 | 线程是在跑还是在等；等锁还是等别的 | tracepoint（sched_switch / futex） | off-CPU 分布、futex 占比、线程泳道、阻塞判定 |
| `submit` | 提交路径 | 一次请求调了多少次、数据往哪流、驱动放大多少 | probe_stats、span 参数、驱动计数 | 提交路径实测计数、memcpy 方向分布、驱动门铃与提交比值 |
| `stacks` | 内核栈 | 采样时刻 CPU 卡在内核哪条路径 | perf_event | 火焰图、Top self、折叠栈表 |
| `device` | 设备与链路 | 卡本身健康吗；8 卡之间链路通不通、流量偏不偏 | DCMI、npu-smi（`info` / `-t board` / `-t topo` / `-t hccs`） | DCMI 38 指标（利用/频率、HBM/温度/功耗、ECC/PCIe/健康）、HCCS 链路/流量/错误、卡状态表、HCCS 判定 |
| `driver` | 驱动层 | 命令在内核驱动里排了多久；门铃/DMA 是否异常 | kprobe / tracepoint（ioctl、HDC、任务门铃、DMA/IOVA、SVM） | ioctl/HDC/任务门铃/DMA-IOVA/memmap 各图、采集器健康、按卡归属 |
| `memnet` | 内存与网络 | 内存搬运和网络栈是不是瓶颈 | mem_net eBPF + 指标 | memcpy 尺寸/方向、IOVA 尺寸与慢路径、DMA/memcpy 比值、分配方式、HBM 水位/带宽/温度、TCP 发送尺寸与重传、探针健康 |
| `views` | 十视图 | 关键路径、Slack、Roofline、A/B、变化点 | spans + 可选 `ops.jsonl` / `events.jsonl` / `metrics.jsonl` / `sweep.json` / `--ab-a`+`--ab-b` | `views_v2` 十视图：critical_path / summed_delay / slack_cdf / roofline / ab_diff / change_point / load_latency / off_cpu / operator_treemap / service_topology，均带 available/reason |
| `runtime` | 进程、主机与推理服务 | host 侧资源紧不紧；推理端在排队还是执行慢 | procfs、sysfs、Prometheus | proc 16 指标、system 51 指标、Orinfer 17 指标（请求/队列/token/TTFT） |
| `ops` | 算子级 | 具体哪个算子慢、搬了多少字节、算力利用率多少 | msprof op-level trace | op 聚合表、按算子耗时/FLOPs/带宽排序 |
| `baseline` | 机器基线 | 这台机器是什么配置；卡和网卡挂在哪 | sysfs、DMI、npu-smi、version.info | 整机拓扑图（NUMA × CPU/内存 × NPU/网卡 × HCCS）、NUMA 归属表、各部件清单 |

另有一类**派生结论**，不算独立数据源，但需要单独导出给不看图的人：

| ID | 名称 | 内容 |
|---|---|---|
| `verdicts` | 判定与证据 | 阈值判定（`host_lock_contention`、`launch_storm`、`memcpy_dominated` 等）+ 证据数值 + 置信度 |

## 2. 报告分组 → 类别

当前单文件报告的 section 与类别的对应关系（`internal/report/template.html`）：

| section id | 标题 | 类别 |
|---|---|---|
| `guide` | 先读这四段 / 先看结论 / 提交路径 / memcpy 方向 / HCCS 复位 / 门铃比值 | `verdicts`（导读与判定） |
| `host` | 主机侧 CANN 调用 | `host` + `blocking` |
| `s-views` | 十视图：关键路径、Roofline、A/B 与变化点 | `views` |
| `device` | 设备状态与卡间链路 | `device` |
| `runtime` | 进程、主机与推理服务 | `runtime` |
| `driver` | NPU 驱动层 | `driver` |
| `memnet` | 内存与网络侧观测 | `memnet` |
| `s-probestats` | 提交路径实测计数 | `submit` |
| `s-memcpy` | memcpy 方向分布 | `submit` |
| `s-doorbell` | 驱动门铃与提交比值 | `submit` |
| `flame` | 内核栈火焰图 | `stacks` |

![提交路径章节：调用计数 → 数据流向 → 驱动放大](../docs/assets/msprof/submit-chapter.png)

为什么「提交路径」单独成类：这三块原本散在报告顶部，既不是判定也不是某一层的细节。
它们其实是同一条链的三段——**调用次数 → 数据流向 → 驱动放大**；归到 `host` 会漏掉驱动层，
归到 `driver` 会漏掉 host 计数，归到 `memnet` 只覆盖中间一段。

## 3. 指标来源 → 类别

`metrics.jsonl` 的 `source` 字段到类别的映射（导出时按此裁剪 series）：

| source | 类别 |
|---|---|
| `dcmi` | `device` |
| `npu-smi`、`npu-smi-hccs` | `device` |
| `driver-ebpf` | `driver` |
| `memnet-ebpf`、`net-ebpf` | `memnet` |
| `proc` | `runtime` |
| `system` | `runtime` |
| `prometheus:*` | `runtime` |

## 4. 导出形态

### 4.1 看/导列表

| 方式 | 命令 | 产物 |
|---|---|---|
| 终端查看 | `report --list-groups` | 终端表格 |
| 导出 Markdown | `report --list-groups --groups-format md --groups-out groups.md` | 带「导出方式」列的表格 |
| 导出 JSON | `... --groups-format json` | `{groups:[...], export:[{id,in_report,command}]}` |
| 导出 CSV | `... --groups-format csv` | `id,title,question,needs,in_report,command`，带 UTF-8 BOM 便于 Excel |

### 4.2 导出报告

| 方式 | 命令 | 产物 | 适用 |
|---|---|---|---|
| A. 单组 | `report --groups device` | 一个 HTML/MD，只显示该类 | 只看一类 |
| B. 多组 | `report --groups host,device` | 一个文件，显示所选几类 | 相关类别一起看 |
| C. 批量 | `report --split reports/` | `index.html` + 每类一份 | 图太多，分册给人看 |
| D. 全量 | 不带 `--groups`/`--split` | 完整报告 | 归档、全量排查 |

### 4.3 输出格式与图片

- `--format html`（默认）/ `md` / `html,md`。Markdown 是纯文本 + 表格，便于贴工单。
- Markdown 内建**终端字符图**：指标表带 `趋势` 列（`▁▂▃▄▅▆▇█` sparkline），函数/类别/栈/算子表带
  `█`/`░` 占比条。这些在终端、diff、工单里都能直接看，不依赖图片。
- `--images` 用 headless 浏览器把每份导出文档渲染成**一张整页 PNG**（`assets/<id>.png`），
  Markdown 通过 `![...](assets/<id>.png)` 引用；这解决了「Markdown 里没有图」的问题。
- 浏览器缺失或渲染失败**不阻断导出**：HTML/MD 照常产出，Markdown 末尾写
  `> 图表导出不可用：<原因>`。`--browser <path>` 可指定。

已独立成型的产物不需要塞进 report：

- `cann-ebpf baseline` 已经是独立 HTML/JSON/MD（类别 `baseline`）；
- `cann-ebpf ops` 已经是独立 HTML（类别 `ops`）。

## 5. 边界

- 类别是**视图层**的划分，不改变 `spans.jsonl` / `metrics.jsonl` 等原始契约；任何过滤都不改原始证据。
- 一个 section 可能横跨两类（`host` section 同时含 `host` 与 `blocking`）；导出时按 section 归入主类别，避免同一张图出现两次。
- 没有数据的类别**不出空页**，在索引里标注 `unavailable` 与原因。
