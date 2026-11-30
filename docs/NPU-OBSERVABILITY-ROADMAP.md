# NPU 观测能力扩展方案（Huawei Ascend 生态）

> 本文基于 5 个并行 agent 的调研与**真机实测**（<TARGET_HOST>，8×910B2，CANN 9.2.0，driver 25.2.1，kernel 5.10.0-136，容器 `<WORKLOAD_CONTAINER>`）。
> 关联与归因的详细设计见 [NPU-RCA-DESIGN.md](NPU-RCA-DESIGN.md)。

## 0. 结论先行

1. **定位**：本工具是**主机侧、零重启、零侵入**的 CANN 调用与内核/驱动路径观测器。设备/算子级 profiling 属于 `msprof`/`msPTI`，服务/请求级属于 `ms_service_profiler`，可视化属于 MindStudio Insight。**这些不该重做**。
2. **当前最大的短板不是"图少"，是数据本身太薄**：只有整芯百分比 + host span，没有设备侧执行区间、没有逐 pipe/cache 计数器、没有请求身份，所以只能"看图"，给不出结论。
3. **一个关键的可行性事实**：`msprof` 的 **system profiling（sample-based）可以对正在运行的设备在线采样**（实测 3s 窗口总耗时 7.2s，业务存活），能拿到每核 `mac/scalar/mte1/mte2/fixpipe/icache_miss`。这是"能常态化补强设备侧"的唯一通道。
4. **另一个关键约束**：算子级 PMU、msPTI 设备时间线**都必须重启业务**（msPTI 只能进程内订阅，无 attach API；msprof 对运行中 PID 报 `no valid pid values`）。所以设备深诊断只能进维护窗口。
5. **架构约束**：CANN 在容器里、设备在主机，且容器无 `SYS_ADMIN/SYS_PTRACE`。**eBPF 必须跑在主机侧**，容器内只能放进程内组件。
6. **数据处理必须重构**：现在是"采样点直接塞进单文件 HTML"。要改成 采集→规范化→富化→聚合→分层存储→查询→渲染，引入直方图/分位、Parquet、DuckDB、Prometheus。

## 1. 现状：为什么"像 Demo"

| # | 现状 | 问题本质 |
|---|---|---|
| 1 | 指标是**瞬时快照**，每 10–30s 打一个点 | 没有分位数、没有峰值保留；一次 200ms 抖动被平均掉 |
| 2 | 全部数据塞进**单个 HTML**（10 分钟报告 8–9MB，spans.jsonl 200MB） | 无长期存储、无查询、无法回溯对比 |
| 3 | 指标只有**整芯百分比**（`npu_aicore_utilization_ratio`） | 拿不到 cube/mte/cache 等真实瓶颈维度 |
| 4 | host span 与设备活动**没有 join** | 只能人眼对照时间轴 |
| 5 | span 全部是**线程级**（实测 5358 span：batch 0、trace 0、request_id 0） | 请求级临界路径在数据上不可得，不能对外声称 |
| 6 | 结论是**单一 verdict + confidence 打分** | 无证据链、无反证条件，接近黑盒 |
| 7 | 部分数据源**静默为空**（如 `--npu-smi-ext` 声明了 source 却 0 series） | "没数据"被误读成"指标正常"，最危险 |
| 8 | 无多租户、无权限最小化、无版本兼容矩阵 | 不能给第二个人用 |

## 2. 生态定位：做什么、不做什么

| 能力 | 归属 | 我们的策略 |
|---|---|---|
| host CANN API / 内核 / 驱动路径时长、off-CPU、futex、内核栈 | **本工具** | 主力，实时低开销 |
| 驱动 ioctl/HDC/DMA/门铃延迟直方图、按卡归属 | **本工具**（华为原生无对应） | 差异化优势 |
| AI Core 逐 pipe / cache / cube 利用率 | msprof | **消费**，不重写采集器 |
| 设备侧 kernel/memcpy/HCCL 逐算子区间 | msPTI | **消费**，维护窗口采集 |
| 请求/batch/KV cache/PD/MoE 服务指标 | ms_service_profiler | **消费** |
| 设备固件/健康/ECC/PCIe/HCCS 计数 | npu-smi / DCMI | **复用**（已有） |
| 交互式 Timeline / 算子视图 | MindStudio Insight | **导出标准格式**供其消费，不自建 UI |
| 带外运维/集群纳管 | CCAE / FusionDirector | 不做 |

**不做清单（写进架构评审）**：不写 `PROF_*` 二进制解析器（改用官方 `msserviceprofiler parse` 归一成 csv/json/db）；不自研可视化前端（输出 Chrome Trace / folded / 标准 JSON）；不自研 OTLP SDK（复用 `OTEL_EXPORTER_OTLP_*` 语义）。

## 3. 数据源与可行性分级

| 数据源 | 能拿到 | 在线可用 | 需重启 | 开销实测 |
|---|---|---|---|---|
| 本工具 host eBPF | ACL/HCCL 调用时长、off-CPU、futex、内核栈、驱动 kprobe | ✅ | ❌ | 单核 ~2%，3.6µs/事件，RSS +1.3MB |
| `npu-smi` 被动计数 | usages/ECC/PCIe/HCCS **含 tx/rx bytes**、topo、sensors、proc-mem | ✅ | ❌ | 8 卡约 8 进程，30s 一次可接受 |
| `msprof` system profiling（sample-based） | 每核 pipe 利用率、icache_miss、memory_bound | ✅ **实测可行** | ❌ | 3s 窗口 → 7.2s 总耗时 |
| `msprof` app profiling（算子级） | 逐算子 aic_*_ratio、cube_utilization、L2 cache hit、总周期 | ❌ | ✅ | 每次约 20s 后处理，~5MB/14.6k 任务 |
| `msPTI` 设备时间线 | KERNEL/MEMCPY/HCCL/COMMUNICATION 区间 + correlationId | ❌ | ✅（LD_PRELOAD） | 5–8k 记录/s，单订阅 |
| `ms_service_profiler` | 请求/batch/prefill-decode/KV cache/PD/MoE | ❌ | ✅（patcher 注入） | 未量化，依赖重启 |
| DCMI helper | 频率/HBM 带宽/健康/ECC | ✅ | ❌ | 1s 级 |

**立即能补、零风险**：`npu_hccs_tx_bytes_total` / `rx_bytes_total`（实测 `npu-smi -t hccs` 已返回，我们没采）、`-t topo`、`-t sensors`（Soc/SFP/NDIE/HBM 温度）、`-t proc-mem`、`-t common` 当前频率。

## 4. 数据模型与处理管线（重构核心）

### 4.1 四类信号

| 信号 | 形态 | 例子 |
|---|---|---|
| **Metric** | (entity, name, unit, kind∈{gauge,counter,histogram}, ts, value/bucket) | `npu_aicore_mac_ratio`, `npu_ioctl_latency_ns` |
| **Event** | (entity, name, ts, attrs) 离散点 | 降频、ECC 增长、驱动错误 |
| **Span** | (trace_id?, span_id, parent?, start, end, kind, attrs) | host `aclrtLaunchKernel`、device KERNEL |
| **Profile** | 采样栈 / 设备活动记录 | 内核栈 folded、msPTI activity |

### 4.2 实体模型（entity）

`cluster → host → device(NPU-x) → process(pid) → thread(tid) → stream(stream_id) → lane`

- **归属规则**：device 优先取 ioctl 参数里的 dev_id（已实现）；stream 需在 `aclrtCreateStream` 的 uretprobe 抓返回值建立 `handle→stream_id` 映射（当前缺口）。
- **多租户**：从 cgroup v1/v2 与 pid namespace 取 tenant/namespace，作为 label，禁止用进程名。

### 4.3 时钟域与对齐

| 时钟 | 来源 | 用途 |
|---|---|---|
| `mono_ns` | `bpf_ktime_get_ns` / `CLOCK_MONOTONIC` | host 内部对齐（首选） |
| `wall_ns` | `CLOCK_REALTIME` | 跨机、与外部系统 |
| `dev_ns` | 设备时间戳（msPTI/msprof） | 设备侧活动 |

- **换算**：`dev_ns → mono_ns` 用同一 correlationId 的 API start/end 差值中位数估偏移；同时记录 **dispersion（IQR）**。
- **门禁**：`|offset| > 5ms` 或 `IQR > 2ms` → 禁止输出 `exact` 级结论，降级 `inferred` 并写入 `unknowns`。

### 4.4 聚合与存储

| 层 | 技术 | 保留 |
|---|---|---|
| 热 | 内存环形缓冲 + Prometheus remote-write | 原始点，15s–1h |
| 温 | **Parquet**，按 `date/hour/source` 分区 | 1 分钟聚合，含 min/max/p50/p95/p99/count |
| 查询 | **DuckDB**（嵌入式，无服务） | SQL 直查 Parquet，报告从查询生成 |
| 报告 | 单文件 HTML 降级为"导出物" | 不再作为唯一载体 |

**分位数为什么不用平均值**：延迟长尾用均值会掩盖 p99。直方图用**指数分桶**（覆盖 1µs–100ms），保存 `count/sum/min/max` 以便**可合并**（跨时间、跨卡聚合后再求分位）。

**降采样**：每个时间桶保留 `min/max` 与 `p50/p95/p99`，丢弃中间点；峰值永远保留（避免"平滑掉尖刺"）。

### 4.5 管线分层

```
采集(Go/eBPF, msprof, npu-smi)
  → 规范化（统一 cann.observation.v1 schema，版本化）
  → 富化（entity 归属、device/stream/tenant、时钟换算）
  → 聚合（直方图/分位，桶化）
  → 存储（Parquet + Prometheus remote-write）
  → 查询（DuckDB）
  → 渲染（报告/API/Grafana）
```

**Go 与外部组件的边界**：采集与规范化留在 Go（低开销、单二进制）；聚合持久化交给外部（Prometheus/Parquet 写入），避免自造数据库。

## 5. 分析能力

复用并扩展现有骨架（详见 RCA 设计）：

- **8 类瓶颈判据** R1–R8：排队 / host 调度 / 驱动 / 通信 / 设备计算 / 访存带宽 / 降频 / 句柄 churn。每条给出阈值、反证条件、证据强度 A–D。
- **结构化 verdict**：`{verdict, confidence, evidence[{name,value,threshold,source}], counter_evidence[], unknowns[]}`。禁止纯打分。
- **临界路径**：当前只能 step 级（sync 栅栏聚类），必须在输出里写明 `level=thread`，禁止冒充 request 级。
- **异常检测**：robust z（先转速率、n≥30、持续 3 窗口）、PELT 变点、跨卡基线（按角色分组，BH-FDR 控误报）。

## 6. 部署形态

| 形态 | 适用 | 说明 |
|---|---|---|
| **按需诊断**（首发） | 生产排障 | host CLI，≤15s attach，零重启 |
| **常驻 Agent** | SLO/趋势 | systemd，含 watchdog、资源上限、kill switch |
| **Prometheus Exporter** | 接 Grafana | 已实现 `cann_ebpf_*`，需固化命名与 label 基数 |
| K8s DaemonSet | 多节点规模化 | hostPID + privileged + hostPath，二期 |
| 容器内组件 | msPTI/服务级 patch | 仅进程内，需重启注入 |

## 7. 路线图

### P0（2 周）：让数据"可信"，不新增依赖

- [ ] 数据模型落地：`cann.observation.v1` schema + Parquet 写入 + DuckDB 查询，报告改由查询生成
- [ ] 直方图化：驱动延迟、host span 改为指数分桶，输出 p50/p95/p99
- [ ] 零风险补采：`npu_hccs_tx/rx_bytes_total`、`topo`、`sensors`、`proc-mem`、当前频率
- [ ] 输出纪律：`unavailable` 必须显式输出；verdict 增加 `counter_evidence`
- [ ] 修复静默空：`npu-smi-ext` 声明了 source 却 0 series 的情况必须报错而非静默

**验收**：同一 run 可回溯查询；p99 与原始数据独立核算误差 <2%；所有 unavailable 在报告顶部列明。

### P1（4 周）：补上设备侧"能常态化"的那部分

- [ ] 集成 `msprof` system profiling（sample-based），低频轮转（如 60s 采 5s、单卡轮转），解析 `ai_core_utilization_*.csv` → 逐核 pipe 利用率指标
- [ ] Prometheus + Grafana 面板（10 张核心图）+ 3 条告警规则
- [ ] HCCL 通信规则 R4（基线用卡自身历史）
- [ ] 版本兼容矩阵：`(CANN, driver, kernel)` 启动时探测，不硬编码

**验收**：在线采集不影响业务（前后 `/health` 200、吞吐无统计显著下降）；8 卡 pipe 利用率可查；Grafana 可出图。

### P2（8 周）：深诊断与请求级

- [ ] 维护窗口集成 `msPTI`（LD_PRELOAD），`correlationId` join host span，验收匹配率 ≥95%
- [ ] 维护窗口 `msprof` 算子级 PMU（`--aic-metrics` 分组采集）
- [ ] 请求级关联：接 `ms_service_profiler` 的 `request_id`，实现 request→step→span 链路
- [ ] 多租户与最小权限（`CAP_BPF`+`CAP_PERFMON` 替代 root）、审计日志
- [ ] 报告脱敏与分享

**验收**：慢 Sync 的 device 归因匹配率 ≥95%；HCCL 无 correlationId 时必须显式标"时间窗降级"；非 root 可跑通 preflight+attach。

## 8. 风险与需人工确认

| 风险 | 影响 | 处置 |
|---|---|---|
| **HBM 已用 93%**（余量 ~4.5GB） | 设备侧 prof 缓冲可能 OOM | 设备侧采集一律短时、小缓冲，生产验证需人工确认 |
| msPTI 只能进程内订阅 | 生产启用=重启业务 | 只做维护窗口，常驻不做 |
| msprof `--pid` 在 CANN 9.0.1 段错误、9.2.0 才有 `--dynamic` | 跨版本结论相反 | 启动探测 + 能力矩阵，禁止硬编码 |
| 容器无 `SYS_ADMIN/SYS_PTRACE` | 容器内无法跑 eBPF | eBPF 固定主机侧 |
| span 只有线程级 | 不能宣称请求级 CP | 输出 `level=thread`，禁止越级 |
| `correlationId` 仅同 device 唯一、HCCL 无此字段 | 跨卡/HCCL 只能时间窗 | 显式标注 inferred |
| 依赖未公开 API（`libmspti.so` 仅 27 个导出符号） | 小版本升级可能失效 | 薄适配 + fail-soft |

## 9. 需要你决策的三件事

1. **范围**：先做 P0（数据可信）+ P1（设备侧在线 pipe 利用率）？还是直接冲 P2 的请求级链路？
2. **维护窗口**：P2 的 msPTI/算子级采集需要重启 orinfer。有没有可用窗口、多长时间？
3. **交付形态**：首发按需 CLI，还是直接做常驻 Agent + Grafana？

## 10. 参考

- 真机实测证据与命令：见 [NPU-RCA-DESIGN.md](NPU-RCA-DESIGN.md) §9
- [msprof 工具介绍（昇腾社区）](https://www.hiascend.com/document/detail/zh/CANNCommunityEdition/83RC1alpha003/devaids/Profiling/atlasprofiling_16_1156.html)
- [性能数据解析与 MindStudio Insight](https://www.hiascend.com/document/detail/zh/CANNCommunityEdition/82RC1alpha003/devaids/Profiling/atlasprofiling_16_0024.html)
- [OpenTelemetry Traces](https://opentelemetry.io/docs/concepts/signals/traces/)
- CRISP: Critical Path Analysis of Large-Scale Microservice Architectures (USENIX ATC'22)

## 11. 实施状态（P0 + P1）

| 项 | 状态 | 交付物 / 验证 |
|---|---|---|
| P0-3 零风险补采 | 完成 | HCCS tx/rx bytes 本已采集；新增 `-t sensors`（Soc/SFP/NDIE/HBM 温度）、`-t proc-mem`（npu_process_memory_bytes）、`-t topo`（npu_topology_link + npu_device_cpu_affinity）；修复 `npu-smi-ext` 串行超时截断（按设备并发），8 卡全覆盖 |
| P0-5 静默空 | 完成 | 部分/全部设备缺失时输出明确 warning；无数据返回错误而非静默 |
| P0-1/P0-2 数据模型与分位 | 完成 | `cann.observation.v1` 文档（schema+platform+rows+verdicts，带 Validate）；`internal/analytics` 按窗口计算 gauge p50/p95/p99、counter 增量与速率（禁止对累计值求均值）、直方图按快照合并；`cann-ebpf analytics` 输出 CSV 或纯 JSON |
| P1-1 msprof 在线采集 | 完成 | `MSProfSource`：`--msprof --msprof-container <c>`，产出 14 个逐核指标（mac/scalar/mte1/mte2/fixpipe/icache_miss、vec/mte3/memory_bound） |
| P1-2 Prometheus/Grafana | 完成 | `export.RenderMetrics` 导出设备指标（含 histogram bucket/sum/count）；`cann-ebpf metrics` 支持纯指标 run；4 条新告警 + AI Core 面板 |
| P1-3 HCCL 规则 R4 | 完成 | `analytics.EvaluateHCCS`：retry/error 增长（critical/high）、卡间流量倾斜 ≥2×（warning/medium 且带反证）；`analytics --verdicts` |
| P1-4 版本兼容矩阵 | 完成 | `PlatformSource` 输出 `npu_platform_info`（driver/firmware/ascendhal/kernel/arch/cann），缺失项省略而非填空 |

### 11.1 实施中发现并修复的真问题

| 问题 | 现象 | 根因 | 修复 |
|---|---|---|---|
| npu-smi-ext 截断 | PCIe 指标只有 7/8 卡 | 7 子命令 × 8 卡串行 ≈30s，超时打断最后一张卡 | 按设备并发（4 路） |
| 序列身份塌缩 | HCCS 7 条 lane 合并成 1 条，出现假 `resets` | 聚合键只含 metric+source+device | 用完整标签集作序列身份 |
| Prometheus 丢 device | 8 卡序列在 Prometheus 里合并 | `device` 是 Point 字段而非 label | 导出时并入 label |
| 纯指标 run 无法导出 | `cann-ebpf metrics` 对无 spans 的 run 报错 | 只走 `LatestRun`（要求 spans.jsonl） | `BuildAll` + `resolveRun` 支持 metrics-only |
| 累积直方图重复计数 | 窗口分位偏高 | 多快照求和 | 累积型改为保留最新快照 |
| msprof 取消误报 | 采样窗口结束时告警 `signal: killed` | 未区分取消与失败 | 仅在非取消时告警；清理用 `context.WithoutCancel` |
| 报告静默丢弃 msprof | 新采集的逐核指标一条都不显示 | 排序表写的是 `npu_aicore`（DCMI），msprof 是 `npu_ai_core_*`，落最低优先级后被截断 | 补前缀；截断改为**按来源公平分配**，丢弃量逐来源报告 |
| 驱动指标挤占预算 | driver 7502 条吃掉上限，其他来源被砍 | 每个 (handler,cmd,tid,fd,cgroup) 一条序列 | 报告层折叠 `tid/fd/cgroup/signature`（counter 求和、gauge 取最大）：eligible 9898 → 2781，**零截断** |
| npu-smi 源取消噪声 | 采样结束报 `context canceled` | 未区分取消 | 取消时直接返回已采数据，不告警 |

### 11.2 HCCS 计数器回退：实测结论与处理

原始现象：`npu-smi info -t hccs` 的 lane 计数偶尔回退（如 rx_bytes 从 85.6 GB 掉到 250 MB）。

**先验证了"lane 序号错位"这个假设，结论是不成立**：

- 连续 12 次采样中，9 个数组（lane mode / link lane list / link speed / tx/rx packets/bytes / retry / error）
  **长度恒为 7**，不存在长度变化导致的错位；
- `link lane list` 在这台机器上**全部是 `1111`**，没有任何可用于重新对齐的稳定标识；
- 回退后的数值**从 0 重新单调增长且不再回到原值**，说明是计数器被清零，而不是读到了别的 lane。

实测（CPU 侧 95 秒、8 卡）：**40 次 reset / 504 个 lane 采样（约 8%）**，字节与包计数成对出现，
符合 lane 级清零。

因此处理方式是"如实暴露"而不是"换对齐键"：

- 采集端新增 `npu_hccs_counter_reset_total{device,lane,metric}`，每检测到一次回退计数 +1；
- 原始计数照常输出，不修正、不补值；
- `analytics --verdicts` 的 `counter_reset` 继续标注受影响窗口；
- 告警 `CannEbpfHccsCounterResetFrequent`：同一 lane 15 分钟内清零 ≥3 次即提示该 lane 的
  累计量不可跨窗口比较。

**对使用者的含义**：HCCS 的 bytes/packets 不适合当长期累计量（如"总流量"）；看速率时要意识到
reset 窗口的增量不可信，应结合上述指标判断。