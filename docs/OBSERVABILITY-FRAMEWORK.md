# 观测框架

日期：2026-12-01
范围：`cann-ebpf` 一次 run 从采集到结论的完整链路，以及每一步**能说什么、不能说什么**。

这份文档只写代码里已经成立的东西：每一层都标了实现文件，每个判定都标了阈值所在行，每条边界都对应代码里真实的 `status.reason` 或注释。

---

## 1. 要回答的问题

一次推理进程"慢"，可能慢在四个完全不同的地方。框架的价值是把它们**分成可分别证伪的假设**，而不是给一个笼统的"利用率低"。

| 问题 | 需要的证据 | 只有它不够 |
|---|---|---|
| host 侧是不是被阻塞了？阻塞在锁还是别处？ | span 的 off-CPU / futex 时间 | 阻塞 ≠ 慢，要看占比 |
| 是不是在提交海量小任务，算力空转？ | 探针里的调用计数（不是采样） | 计数大 ≠ 单次任务小 |
| 是不是在搬数据（memcpy）而不是下发计算？ | memcpy 的字节数、方向、耗时占比 | 占用高 ≠ 该优化 |
| 设备侧是不是真的忙？HBM / 链路是否健康？ | DCMI / HCCS 周期快照 | 固件读数 ≠ 内核视角 |

---

## 2. 五层结构

![观测框架](images/observability-framework.svg)

```text
+------------------------------------------------------------------------------------------+
| ① 采集 COLLECT                                                                           |
|   uprobe(ACL/HCCL 37 函数) · tracepoint(sched_switch / futex) · kprobe(driver)           |
|   perf_event 99Hz · DCMI · npu-smi/HCCS · msprof · procfs/sysfs · Prometheus             |
|   另有探针内计数 entries：调用次数只认它，不认采样到的 span                              |
|   代码：internal/probes · internal/metrics · internal/stacks                             |
+------------------------------------------------------------------------------------------+
                                          |
                                          v   写入 run 目录：字段固定，可离线回放
+------------------------------------------------------------------------------------------+
| ② 契约 CONTRACT                                                                          |
|   spans.jsonl(entry/exit + offcpu_ns/futex_ns) · metrics.jsonl(name/unit/labels/t/v)     |
|   stacks.folded + stacks.meta.json                                                       |
|   可选：device.jsonl · probe_stats.json · offcpu.jsonl · sweep.json · manifest.json      |
|   代码：internal/runlog · internal/stacks                                                |
+------------------------------------------------------------------------------------------+
                                          |
                                          v   折成可判读的形状
+------------------------------------------------------------------------------------------+
| ③ 视图 VIEWS                                                                             |
|   分位带 · 时间×函数热力 · 延迟热图 · 次秒相位 · 尾 cohort · off-CPU                     |
|   线程泳道 · 函数 treemap · 服务拓扑 · 负载-延迟 · 内核栈火焰图                          |
|   缺采样就断线；视图不可用时写明理由，不画空图                                           |
|   代码：internal/report（每个视图都带 status.reason）                                    |
+------------------------------------------------------------------------------------------+
                                          |
                                          v   阈值 + 证据 → 结论（附置信度）
+------------------------------------------------------------------------------------------+
| ④ 判定 DIAGNOSE                                                                          |
|   host_lock_contention / host_blocked_non_futex / host_cpu_running / mixed               |
|   launch_storm(≥5000 次/秒) · memcpy_dominated(≥50%) · handle_churn(≥50 次/秒)           |
|   hbm_pressure(余量<5%) · blocking_unknown(没采到阻塞)                                   |
|   代码：internal/diagnose（阈值写成常量，带实测依据）                                    |
+------------------------------------------------------------------------------------------+
                                          |
                                          v   渲染成一个能拷走的文件
+------------------------------------------------------------------------------------------+
| ⑤ 呈现 REPORT                                                                            |
|   单文件 HTML：左侧目录 · 页头运行信息 · 结论卡 · 按来源分组的图表卡                     |
|   每张图附「指标说明」：测什么 / 怎么看 / 哪里不能信                                     |
|   另出 Prometheus exporter 与 Grafana dashboard                                          |
|   代码：internal/report/template.html · deploy/                                          |
+------------------------------------------------------------------------------------------+

三条规矩：采样 ≠ 计数 | host 耗时 ≠ 算子耗时 | 缺失 ≠ 0
```

---

## 3. 采集层

一个源一个节奏，节奏不同就不能横向相加。

| 源 | 机制 | 节奏 | 产物 | 代码 |
|---|---|---|---|---|
| host 调用（ACL/HCCL） | uprobe，entry/exit 配对 | 每次调用都记，不采样 | `spans.jsonl` | `internal/probes/functions.go`（37 个函数 × 8 个 category）、`internal/probes/run.go` |
| 阻塞（off-CPU / futex） | tracepoint：`sched_switch`、`sys_enter_futex` / `sys_exit_futex` | 事件驱动 | 写入 span 的 `offcpu_ns` / `futex_ns` | `internal/probes/blocking_common.go` |
| 驱动层 | kprobe（DMA/IOVA、HDC、ioctl、doorbell） | counter + 直方图 | `metrics.jsonl`（`driver-ebpf`） | `internal/metrics/driver_ebpf_linux.go` |
| 内核栈 | perf_event，默认 99 Hz，上限 999 Hz | 采样 | `stacks.folded` + `stacks.meta.json` | `internal/stacks/collector_linux.go` |
| 设备 | DCMI 固件 | `--metrics-interval`，默认 1 s | `metrics.jsonl`（`dcmi`） | `internal/metrics/dcmi*.go` |
| 链路 | npu-smi 逐 lane 读寄存器 | 同上 | `metrics.jsonl`（`npu-smi` / `npu-smi-hccs` / `npu-smi-ext`） | `internal/metrics/npu_smi*.go` |
| 算子 pipe | msprof 系统视图 | 同上 | `metrics.jsonl`（`msprof`） | `internal/metrics/msprof.go` |
| 进程 / cgroup / 主机 | procfs、sysfs、cgroup 账本 | 同上 | `metrics.jsonl`（`proc` / `cgroup` / `system`） | `internal/metrics/proc*.go`、`system*.go`、`cgroup.go` |
| 推理端 | Prometheus `/metrics` 抓取 | 同上 | `metrics.jsonl`（`prometheus:<job>`） | `internal/metrics/prometheus*.go` |
| 采集器自身 | BPF 探针内计数 | 程序退出时落盘 | `probe_stats.json` | `internal/probes` + `internal/report/probestats.go` |

两条实现上的约定：

- **所有指标源共用 `--metrics-interval`**（`cmd/cann-ebpf/attach.go`），所以 `metrics.jsonl` 里不同 source 的时间戳可以关到同一根轴上；报告只对缺失采样断线，不前向填充。
- **不要用 span 条数推断调用次数**：span 走的是 ring buffer，会受采样/丢包影响；调用次数只认 `probe_stats.json` 的 `entries`（`--max-spans` 只影响呈现，不影响统计口径）。

---

## 4. 契约层

一次 run 目录就是完整证据包，可以整包拷走、离线回放。

| 文件 | 内容 | 关键字段 | 坑 |
|---|---|---|---|
| `manifest.json` | run 元信息 | `status`、`started_at`、`ended_at`、`host`、`kernel` | 只有 `status=complete` 的 run 才该进报告/导出 |
| `spans.jsonl` | 每次 host 调用的 entry/exit | `function`、`category`、`start_ns`、`end_ns`、`offcpu_ns`、`futex_ns`、`pid`、`tid` | `offcpu_ns` 缺失 = 阻塞探针没开，不是"没阻塞" |
| `metrics.jsonl` | 每个采样点的指标 | `name`、`kind`、`unit`、`source`、`labels`、`t`、`v` | counter 要看斜率；`labels` 基数直接决定图例可读性 |
| `stacks.folded` | 折叠栈，`frame;frame;... count` | 栈路径 + 样本数 | 是采样命中次数，不是请求数 |
| `stacks.meta.json` | 采样元信息 | `frequency_hz`、`samples`、`unique_stacks`、`symbol_coverage` | 符号覆盖率低时，火焰图会大量落在 `[unknown]` |
| `device.jsonl`（可选） | 设备侧 KERNEL/MEMCPY/HCCL 区间 | `kind`、`start_ns`、`end_ns`、`correlation_id` | 没有它就只能给 host 侧视图，不能声称端到端 |
| `probe_stats.json`（可选） | 探针内计数 | `function`、`entries`、`emitted` | 有它才能区分"采样少了"和"调用真的少" |
| `offcpu.jsonl`（可选） | 精确 off-CPU 区间 | `pid`、`tid`、`span_id`、`start_ns`、`end_ns` | 有它才把 off-CPU 从"聚合"升级为"精确" |
| `sweep.json`（可选） | 多并发档位的压测结果 | `concurrency`、`qps`、`ttft_*`、`latency_*` | 少于 4 档时 `load_latency` 视图显式不可用 |

---

## 5. 视图层

视图只做一件事：把契约折成"能一眼判断形状"的图。每个视图都带 `status`，不可用时给理由，不给空图。

| 视图 | 回答什么 | 前提 | 实现 |
|---|---|---|---|
| `aggregate_bands` 分位带 | 延迟分布随时间的漂移，p95 与 p50 是否拉开 | 按函数分桶 | `internal/report/cohort.go` |
| `latency_heatmap` 延迟热图 | 亮块上移 = 整体变慢 | 对数延迟分桶 | `internal/report/heatmap2d.go` |
| `subsecond_heatmap` 次秒相位 | 固定相位触发 = 定时器/轮询 | 事件时间戳 | `internal/report/heatmap2d.go` |
| `tail_cohort` 尾 cohort | 慢尾里哪些函数占比更高（相关性，非因果） | 慢尾阈值 | `internal/report/cohort.go` |
| `off_cpu` 阻塞 | 时间花在等还是在算 | `offcpu_ns` 或 `offcpu.jsonl` | `internal/report/offcpu.go` |
| `operator_treemap` 耗时占比 | 面积 = 总耗时 | 有 device 证据才叫算子；否则是 host 聚合（inferred） | `internal/report/treemap.go` |
| `service_topology` 服务拓扑 | 有没有跨服务调用 | 需要 trace 上下文 | `internal/report/topology.go` |
| `load_latency` 负载-延迟 | 拐点在哪 | `sweep.json` ≥ 4 档 | `internal/report/sweep.go` |
| 内核栈火焰图 | 采样时刻内核在跑哪条链 | `stacks.folded` | `internal/report/flamegraph.go` |

---

## 6. 判定层

结论不是"图看着像"，而是**阈值 + 证据**。所有阈值都在代码里，报告里会连同证据一起打印。

| verdict | 触发条件 | 阈值出处 | 置信度 | 主要误判风险 |
|---|---|---|---|---|
| `host_lock_contention` | off-CPU 占比 ≥ 50% 且 futex 占比 ≥ 30% | `diagnose.go:879` | `0.5+0.3r+0.2f` | futex 只覆盖 glibc 路径，自旋锁不计入 |
| `host_blocked_non_futex` | off-CPU ≥ 50%，futex < 30% | `diagnose.go:886` | `0.4+0.3r` | 阻塞可能来自驱动等待，需驱动侧证据 |
| `host_cpu_running` | off-CPU < 20% | `diagnose.go:893` | 0.60 | 只说明 host 没阻塞，**不等于** device_bound |
| `host_blocking_mixed` | 20% ≤ off-CPU < 50% | `diagnose.go:901` | 0.30 | 混合态，别硬下结论 |
| `blocking_unknown` | 没有 offcpu/futex 采样 | `diagnose.go:872` | — | 探针没开，不是"没阻塞" |
| `launch_storm` | 最忙的 launch 函数 ≥ 5000 次/秒 | `probestats.go:77` | 0.75 | 需要 `probe_stats.json`；只有 span 时给不出 |
| `memcpy_dominated` | memcpy 占 host API 总耗时 ≥ 50% | `workload.go:22` | 0.70 | 只统计带 `SizeBytes` 的 memcpy API |
| `handle_churn` | stream/event 创建销毁 ≥ 50 次/秒 | `workload.go:26` | 0.60 | 稳态正常值在 5/s 以下 |
| `no_submit_observed` | 窗口内 submit 类 span 为 0 | `workload.go:145` | 0.50 | 只说明"没观察到"，不等于没发生 |
| `hbm_pressure` | 最低 HBM 余量 < 5% 且有慢 memory 调用 | `diagnose.go:66` | 0.60 | 需设备侧证据确认 |

判定是**假设**，不是定论：每条都带 `evidence`，报告里排在图表前面，读完结论再去找证据。

---

## 7. 边界（写死在代码里的"不能说什么"）

| 不能说 | 为什么 | 代码里的表现 |
|---|---|---|
| "host span 耗时 = 算子耗时" | uprobe 只看到 API 进出，不含 AI Core 执行 | 报告页注：不含 AI Core 算子时间；treemap 标注 `inferred` |
| "span 条数 = 调用次数" | ring buffer 会丢/采样 | `probe_stats` 才有 `entries`；`launch_storm` 只认计数 |
| "驱动层能分卡" | 采集端只看到 `/dev/davinci_manager` | 报告驱动区注：整机聚合，不能分卡 |
| "火焰图 = 耗时" | 是 99 Hz 采样命中次数 | `flamegraph.status.confidence = partial` |
| "服务拓扑是端到端的" | span 没有 trace_id/span_id 传播 | `service_topology.status.reason` 写明 process scope only |
| "负载-延迟拐点" | 需要 ≥ 4 个并发档位 | `load_latency.status.reason = sweep.json not provided` |
| "设备 busy 能直接归因" | 区间并集，可能与 kernel/memcpy/HCCL 重叠 | 报告页注：可能有重叠 |
| "缺失就是 0" | 缺失是没采到 | 图断线，卡片不出现，`status.reason` 说明原因 |

---

## 8. 使用路径

```bash
# 1. 采一次（host span + 指标 + 阻塞）
cann-ebpf attach --profile orinfer --duration 600s --out runs/

# 2. 采内核栈（可选，但报告里最直观的一页）
cann-ebpf stacks --duration 30s --input <pid> --out runs/<run>/stacks

# 3. 出结论（和报告里的判定同源）
cann-ebpf diagnose --input runs/<run>

# 4. 出报告（单文件 HTML，站点同款样式）
cann-ebpf report --input runs/<run> --stacks runs/<run>/stacks --out report.html

# 5. 接 Prometheus（可选）
cann-ebpf metrics --input runs --listen 127.0.0.1:9101
```

---

## 9. 扩展点

| 想加什么 | 改哪里 | 别忘了 |
|---|---|---|
| 新的 host 函数 | `internal/probes/functions.go`（ID + category） | 同一个 ID 不能复用，否则历史 run 会串味 |
| 新的指标源 | `internal/metrics/`，实现 `Source`（`Name` / `Interval` / `Start`） | 加进 `--metrics-sources` 白名单，否则不采 |
| 新的视图 | `internal/report/` + `ReportViews`/`ReportViewsV2` 字段 | 必须给 `ViewStatus`，不可用时要能说理由 |
| 新的判定 | `internal/diagnose/`，返回 `Verdict` | 阈值写成常量并注释实测依据，证据写进 `Evidence` |
| 新的图表类型 | 报告模板的目录 + 一次 `kind` 映射 | 没有数据就跳过卡片，不要画空图 |
