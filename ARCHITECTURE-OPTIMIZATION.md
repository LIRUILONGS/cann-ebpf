# 架构优化：从 AgentSight / AgentPProf 借鉴什么

日期：2026-12-08
范围：只做架构分析与方案；本文件第 5 节的 P0 切片已在本次提交中落地，其余为待办。
参考材料：

- AgentSight: System-Level Observability for AI Agents Using eBPF（PACMI'25，arXiv 2508.02736）
  <https://arxiv.org/abs/2508.02736> · <https://github.com/eunomia-bpf/agentsight>
- AgentPProf: Semantic Profiler for AI Agents（AgenticOS @ SOSP 2026, paper 27）
  <https://os-for-agent.github.io/papers/AgenticOS_SOSP_2026_paper_27.pdf>
- AgentSight 仓库内的设计笔记：`docs/design/materialized-view-architecture.md`、
  `docs/design/visexp/semantic-operation-profiling.md`、`docs/design/view-session-process-model.md`
- AgentSight `CLAUDE.md` 的组件边界（bpf / agentsight-capture / analysis extension / ext-web）

## 1. 两个项目真正值得抄的东西

先说结论：AgentSight 的 **TLS 抓包 + LLM 语义分析** 对 cann-ebpf 没有直接价值（我们观测的是 CANN host 调用，
不是 LLM 流量，也不应读取业务内容）。可复用的其实是它的**工程分层**和 AgentPProf 的**profile 数据模型**。

| 参考点 | 出处 | 对我们的意义 |
|---|---|---|
| **Single materialized view 作为采集与消费的唯一边界** | AgentSight `materialized-view-architecture.md`：“There is no JSONL persistence or replay path”，消费端只读 `MaterializedView` | 我们现在每个消费者（`diagnose`、`report`、`export`、`metrics`）各自 `runlog.ReadSpans` 再各自聚合，口径容易漂移 |
| **Row-oriented sinks**：一个读模型 → SQLite/OTel/CLI/Web 多个 sink | 同上 `ViewSink` trait | 我们缺“一个读模型 + 多 sink”的结构；现在是“多个消费者 + 各自重算” |
| **Profiling ≠ tracing**：profile 回答“跨 run 的资源归到哪类责任”，trace 回答“这次 run 哪一步错了” | AgentPProf §1、§6 | 我们已有 trace（`trace`）、诊断（`diagnose`）、单 run 仪表盘（`report`），**缺 profile**：跨 run 的可加归因 |
| **Uniform operation + query-time stack**：operation 是带字符串字段与可加 measure 的扁平记录；stack 是查询期选的字段序列 | AgentPProf §3.1；仓库 `semantic-operation-profiling.md` 的 `Operation{parent,kind,name,value}` 与 fold 算法 | 直接对应我们的 JSONL → 折叠路径 → pprof；口径可换而证据不变 |
| **Additive measure 必须守恒**：父子可加，总量守恒 | AgentPProf §3.1/§5.1（exact conservation） | 我们的 `wall/offcpu/device/count` 都可加；利用率、p95、busy% 不可加，不应进 profile |
| **标准输出格式**：pprof protobuf | AgentPProf §4 | 不自己造可视化，直接给 `go tool pprof` / speedscope / 现有火焰图渲染器 |
| **显式 provenance / confidence**：不可匹配就不归属 | AgentSight `view-session-process-model.md` 的 invariant：“Every session-level OS attribution must be explainable by a match” | 与我们既有 `attribution.level`、`available/reason` 契约同构；profile 里体现为 `not_applicable` / `unmeasured` 计数 |
| **删除优先的重构纪律** | AgentSight 设计笔记里的 deletion-first checklist | 我们的 `experiments/report-views` 与主模块重复实现，应该收敛而不是继续加 |

不抄的部分及理由：

| 不抄 | 理由 |
|---|---|
| TLS/SSL uprobe 抓 prompt | 我们观测对象是 CANN/ACL/HCCL 调用；读业务内容违反项目硬约束（不读 prompt/tensor/payload） |
| 二级 LLM 做语义分析 | 引入非确定性、成本与数据外流风险；cann-ebpf 的结论必须可复核、可回溯到原始证据 |
| 实时 Web UI + 内存态 snapshot | 我们的交付形态是离线证据 + 单文件 HTML；实时 UI 属另一条产品线，不是本轮架构问题 |
| WebAssembly 组件运行时 | 与当前复杂度不匹配 |

## 2. cann-ebpf 现状（基于代码，不基于文档声称）

### 2.1 分层现状

```text
采集        attach / stacks / sample        （已实现，独立）
证据        run 目录 JSONL + manifest        （已实现，哈希封存，不可变）
读模型      diagnose.Input                   （部分实现：只有“全部 span 进内存”的形态）
消费者      diagnose / report / export / metrics / trace / profile(新)
```

问题集中在“读模型 → 消费者”这一段：

1. **重复聚合**：`internal/report`（约 1.2k 行主文件）自己实现 function/category/lane/heatmap/CDF/device join；
   `internal/diagnose`（约 1.2k 行）自己实现过滤与 top-slow；`internal/export` 再实现一遍指标导出。
   三处各自遍历 `[]runlog.Span`，新增一个口径要改三处。
2. **只能单 run、必须全量入内存**：`diagnose.Load` 把整个 `spans.jsonl` 读成 `[]runlog.Span`。10 分钟
   run 约 20 万 span 尚可，跨 run 聚合或长窗口会线性放大内存。
3. **十视图契约断裂**：`internal/report/views_v2.go` 声明了 10 个视图的 JSON 结构，但
   `ReportViewsV2` 只接了 4 个（`load_latency`、`off_cpu`、`operator_treemap`、`service_topology`）。
   其余 6 个 builder（`criticalpath`、`roofline`、`slack`、`compare`、`changepoint` 等）位于
   **独立 Go module** `experiments/report-views`，主模块无法 import，`grep` 确认无任何引用。
   这是“看起来有十视图、实际只有四视图”的结构性原因。
4. **没有跨 run 语义**：`report` 一次只处理一个 run；A/B 靠 `--ab-a/--ab-b` 两个特例参数；没有统一的
   “同 workload 多次 run 折叠/差分”能力。
5. **完整性口径分散**：`device.MatchRate`、`report.Summary.DeviceMatchRate`、`diagnose` 的 unknown 理由
   各自定义。缺少一个统一的“这张图有多少是实测的”计数器。

### 2.2 与参考项目的差距

| 能力 | AgentSight / AgentPProf | cann-ebpf 现状 |
|---|---|---|
| 统一读模型 | 有（MaterializedView） | 无（各消费者自建） |
| 多 sink | 有（SQLite/OTel/CLI/Web） | 无（每 sink 一套） |
| 跨 run profile | 有（pprof） | **本轮新增** |
| 标准 profile 格式 | pprof | 本轮新增 pprof/folded/json |
| 显式不可用语义 | provenance/confidence | 有（`available/reason`、`attribution.level`），继续保持 |

## 3. 目标架构

```text
            ┌───────────────────────────────┐
采集层      │ attach / stacks / sample      │   （不变）
            └───────────────┬───────────────┘
                            │ 只写不可变证据
            ┌───────────────▼───────────────┐
证据层      │ run/ : spans.jsonl            │
            │        device.jsonl           │   manifest 哈希封存（不变）
            │        hardware.jsonl         │
            │        metrics.jsonl          │
            └───────────────┬───────────────┘
                            │ 流式读取（ScanSpans，有界内存）
            ┌───────────────▼───────────────┐
读模型层    │ Operation  (source/kind/name/  │   ← 新增 internal/profile
            │  category/thread/pid/dev/…     │
            │  + additive measures)          │
            └───────────────┬───────────────┘
                            │ 查询期：Filter + View(stack, measure)
            ┌───────────────▼───────────────┐
视图层      │ Result: folded paths +         │
            │  measured/filtered/na/         │
            │  unmeasured/below_min counters │
            └───────────────┬───────────────┘
                            │ 多 sink（同一 Result）
            ┌───────────────▼───────────────┐
呈现层      │ summary │ folded │ pprof │ json │  ← profile 命令
            │ report.html（后续复用 Result）  │
            │ diagnose（后续复用 Operation）  │
            └───────────────────────────────┘
```

三条硬规则：

1. **证据层只增不改**：任何新视图都不能回写 `spans.jsonl`/`device.jsonl`（与现有 manifest 哈希契约一致）。
2. **读模型是唯一投影点**：新增聚合口径先进 `Operation`/`View`，不允许再在某个 consumer 里临时遍历
   `[]runlog.Span` 算一套（否则又会回到现在的重复聚合）。
3. **不可用必须显式**：`not_applicable`（该 measure 不属于该 source）与 `unmeasured`（适用但没采到）
   分开计数，**不允许用 0 表示缺失**。

## 4. 为什么先做 profile，而不是先重构 report

按“风险 / 收益 / 可验证性”排序：

| 候选 | 收益 | 风险 | 可验证性 | 结论 |
|---|---|---|---|---|
| 先抽 `Operation` 读模型 + profile | 高（补齐跨 run 能力，且天然是读模型的第一位消费者） | 低（全新包，不动既有命令） | 强（可对合成证据 + 单测断言） | **本轮做** |
| 先重构 `report`（1155 行）拆视图 | 中 | 高（HTML 契约、截图、现有 QA 全要回归） | 中 | 下一轮 |
| 先合并 `experiments/report-views` 六视图 | 中 | 中（独立 module、接口未对齐） | 中 | 下一轮 |
| 先换 SQLite 读模型 | 低 | 高（引入存储依赖，破坏“纯只读文件”交付） | 弱 | 暂不做 |

理由：profile 是**加法**——新增一个只读命令和一个纯函数包，不改任何既有行为，出问题可整包回退；
同时它把“Operation + View + 可加 measure + 完整性计数”这套抽象先立起来，后面的 report/diagnose
才有共同的落点。

## 5. P0（本次已落地）

新增：

| 路径 | 作用 |
|---|---|
| `internal/profile/op.go` | `Op`（统一 operation）+ `OpFromSpan`/`OpFromDevice` + 维度/measure 定义与校验 |
| `internal/profile/view.go` | `Filter`、`View`（预设）、`Result`（折叠 + 完整性计数）、`TopPaths`/`TopLeaves` |
| `internal/profile/load.go` | run 发现（目录 / runs 根 / 文件）+ 流式加载 + 多 run 折叠 |
| `internal/profile/pprof.go` | 标准 pprof protobuf 编码（手写 wire format，零新依赖），`.gz` 自动压缩 |
| `internal/profile/sink.go` | `summary` / `folded` / `json` 三个 sink |
| `internal/profile/diff.go` + `diff_sink.go` | 跨 run 有符号差分（P1-3）：`Diff`、`PathDelta`、text/json sink |
| `cmd/cann-ebpf/profile.go` | `cann-ebpf profile` / `profile diff` 命令（共享 flag 解析、校验、退出码、产物落盘） |
| `internal/runlog/span.go` | 新增 `ScanSpans`（流式、有界内存），`ReadSpans` 复用它并保留部分结果 |
| `internal/device/device.go` | 同上 |

对应文档：`docs/PROFILE.md`、`docs/PROFILE-REAL-RUN.md`。

验证（本机 Windows + Go 1.24.11）：

- `go build ./...`、`go vet ./...` 通过；Linux/arm64 交叉编译通过；
- `go test ./...` 全绿（顺带修了两个既有的 Windows-only 测试断言：`stacks` 默认输出路径的
  分隔符、Windows 不支持 chmod 位）；
- 合成证据实跑：`summary`/`folded`/`json`/`pprof` 四种格式均产出；`go tool pprof -top` 可直接读取，
  `flat`/`cum` 与 expected 一致；
- 独立评审（一名 subagent 逐字段核对 pprof wire format 与计数口径）提出 2 个 Blocking + 9 个
  Should-fix，已在本轮修复：
  - `--no-spans --no-device` 曾被零值默认逻辑反转成“全读”，现改为零值即不读；
  - 截断/坏 JSONL 曾在 folded/pprof 下静默 exit 0，现统一 stderr 告警并以 4 退出（仍写出部分产物）；
  - `wall` 在时间字段全缺时曾被当成 0，现记 `unmeasured`；
  - host span 缺失 `dev_id` 曾归到 `davinci0`，现显式 `(unknown-device)`；
  - 补了 pprof wire-format 自检（string table/location/function 引用、leaf-first）、gzip 与裸
    protobuf 字节一致性、非证据文件拒绝、重复目录去重、`--min-value` 不影响 completeness 等用例。

未验证：真实 8 卡 run 的 profile 数值、`--blocking off` run 的 `unmeasured` 计数、`device` 视图在真实
msPTI 数据上的 `kind` 分布。这些需要目标机证据，按项目惯例标注为“代码完成，待上机复核”。

### 5.1 真机复核（2026-12-08，8×910B2）

已在生产环境完成验证，二进制约 16.3 MB，SHA-256 `35ccf6da…91bf5`（两次构建哈希一致）。
完整记录见 `docs/PROFILE-REAL-RUN.md`，关键结果：

| 项 | 结果 |
|---|---|
| 1,063,565 span / 649 MB | 49.76 s，峰值 RSS **23 MB**，总量与独立 Python 求和完全相等 |
| 173,303 条真实 msPTI 记录 | KERNEL/MEMCPY/API/HCCL 四类，总量 42,758,604,684 ns 完全相等，1,472 折叠路径 |
| `--blocking off` 的 67,928 span | 全部 `unmeasured`，`total=0`，`paths=0`（不补 0） |
| `--blocking on` 的现场 run | 1,523 ops / 1,496 measured / 27 unmeasured（嵌套 span 设计上不采样） |
| pprof | 真实 host/device 两份 profile 均可被 `go tool pprof -top` 读取 |
| diff | 真实 V4 两窗口 +6.08%、合成 device −35.58%、连续现场采集 +7.74% |
| 生产安全 | 四次 10s attach：health 200→200、service active、uprobe 残留 0、dropped 0 |

真机测试额外发现并修复：

- `attach` 的 manifest `tool_version` 陈旧为 `0.6.0-m2`（`probes.DefaultToolVersion` 未随 CLI 更新），
  现在显式传入 CLI 版本，`live3` 实测为 `0.7.0`；
- wrapper 目录（`runs/<name>/attach/`）在跨 run 发现时被静默忽略，现在输出告警，只有嵌套证据时明确报错。

## 6. P1/P2 待办（按优先级）

### P1-1 ✅ `report` 复用读模型（2026-12-08 完成，已合入 main）

- 新增 `internal/report/readmodel.go`：`reportOps` 把每个 span 投影为 `profile.Op`，`spanDurationNS`
  改为委托 `profile.OpFromSpan`。report 的 duration 语义不再自己实现；
- report 仍保留 percentile / heatmap / scatter / TID 泳道等只有它需要的逐 span 细节，不强行折叠
  （这是架构文档原本就警告的边界）；
- 等价性证明（在合入 P1-2 后的分支上对 `origin/main` v0.8.0 复测）：同一真实 run（111,529 spans、1,024
  metric series）用 **v0.8.0 原版二进制** 与交付二进制各生成一次报告，解析内嵌 `DATA` JSON 做深度比较，
  **除 `generated_at` 与新增的 `views_v2` 负载外所有字段完全一致（差异 0 条）**；
- 单测：`readmodel_test.go` 用 6 种时间形态断言与旧实现逐值相等，并覆盖空 function/category fallback。

### P1-2 ✅ 六视图归位（2026-12-08 按新架构合入 main）

`main` 在安全重写后重构了 report（chapters/groups/ECharts，旧十视图渲染器被移除），因此没有再回灌旧模板，
而是把**数据层**与**新呈现层**分别接上：

- 数据层：`internal/report/{criticalpath,slack,roofline,compare,changepoint}.go` 移入主模块，
  `ReportViewsV2` 由 4 字段补齐为 10 字段；`critical_path`/`summed_delay`/`slack_cdf` 共用一张 DAG，
  `roofline` 读 `ops.jsonl`，`ab_diff` 读 `--ab-a/--ab-b` 且强制 `--ab-workload-id`，
  `change_point` 复用 metrics、损坏 events 只降级注释并写明原因；
- 呈现层：新增 `s-views` 分区（`#viewsV2Grid`）与 `views` 导出类别
  （`--groups views`），为十个视图全部实现 ECharts 渲染器（原先 4 个只显示文字摘要），并在分区可见后再初始化图表，避免隐藏容器上的 0 宽空画布；
  十视图共用 `available/reason/source/confidence`，缺证据显示原因，不画空图；
- 文档同步：`docs/OBSERVATION-CATEGORIES.md` 增加 `views` 类别与 `s-views` 映射，README 报告视图表补齐十项；
- 验证：
  - `go test ./...` 24 个包全绿（含 10 视图契约测试、8 个合成集成测试、template 的 JS 语法与容器接线守卫）；
  - 合成“全证据”报告：`views_v2` 10 键，6 个视图有图、4 个不可用显示原因；
    Edge headless 渲染 10 张卡、无 `undefined/NaN` 文本泄漏，`s-views` 分区按可用性显示；
  - 真实 run 旧新 `DATA` JSON 对比：既有字段除 `generated_at` 外零差异，`views_v2` 由 4 键变 10 键。

> 本轮同时修复了仓库既有的脱敏守卫失败：`docs/report-groups/*.html` 里遗留的真实主机名已替换为占位符，
> `go test ./internal/policy` 现在通过（该问题在本次提交前就存在）。

交付二进制（profile + P1-1 + P1-2）：18,944,368 bytes，SHA-256
`14c9e61c1a20baa5a1b9b07a5bf55e6048a6fc9ad85a6043d3ebaf5663743434`；
profile 真机证据（`docs/PROFILE-REAL-RUN.md`）由 0.7.0 基线 `35ccf6da…91bf5` 采集，
合入后用同一证据重跑，`total=85662326762 / ops=1063565` 与原文一致。

### P1-3 ✅ 跨 run 差分（已实现并真机验证，2026-12-08）

- `cann-ebpf profile diff --a <run> --b <run> --view ... --format summary|json`：对同一 stack 维度的
  folded 值做 signed diff（`delta = candidate - baseline`，正数=退化），输出 Top 退化/改善路径；
- 两侧 measure/stack 不一致直接报错；同一组 run 自比较输出告警；baseline 为 0 时不输出无穷大百分比；
- 真机验证：真实 V4 两窗口、合成 device 两次 run、连续两次现场 10s 采集（见
  `docs/PROFILE-REAL-RUN.md` §4）；
- 可比性仍由调用方负责：没有固定 workload 时 diff 只验证机制，不下性能结论。

### P2-1 ✅ profile 作为 run artifact（2026-12-08 实现）

- `cann-ebpf attach` 默认写 `<run>/profile.json`（`--profile-json auto|off`），内容为
  `cann.profile.v1` summary；写入后追加到 `manifest.json` 的 `artifacts[]`
  （`kind=profile_json`，含 bytes 与 SHA-256），不改动 spans/device 与既有 segment 哈希；
- 部分证据读取时仍写部分 profile，并在 stderr 输出 `profile_json_error=` 与 warning；
- 单测覆盖：有 spans 时生成+登记+幂等、无 spans 时跳过、manifest 状态不变；
- 真机验证：10 秒现场 attach 产出 `profile.json` 并出现在 manifest artifacts 中，服务 health/残留不变。

### P2-2 OTel/Tempo 导出

- 把 `Result` 的 folded 路径映射为 OTel scope/attributes，复用现有 `metrics` exporter 的 HTTP 形态；
- 不引入常驻服务，保持“只读文件 → 可选导出”。

## 7. 与既有硬约束的一致性

| 约束 | 本轮是否遵守 | 说明 |
|---|---|---|
| 不改原始证据、不补造 | 是 | profile 只读；`unmeasured`/`not_applicable` 分开计数，不补 0 |
| 不读 prompt/tensor/payload | 是 | `Op` 只有元数据字段；device 的 `name` 来自既有 schema |
| 不重启/不注入目标服务 | 是 | 纯离线文件分析，单测不需要 NPU |
| 不覆盖旧证据目录 | 是 | `profile --out` 只写调用方指定文件；不写 run 目录 |
| 不把 host 时间说成设备时间 | 是 | `wall`/`offcpu` 只对 span 适用；`device` 只对 device 记录适用 |
| 不把 batch 窗口说成单 request | 是 | `batch` 维度仅作折叠维度；`docs/PROFILE.md` §8 明确边界 |
| 缺证据必须显式 unavailable | 是 | 四个计数器 + `completeness`；空 profile 不报错但 counters 会说明原因 |

## 8. 不建议做的事

1. **不要为了“统一”把 `report`/`diagnose` 一次性重写成走 profile**。它们的现有契约（HTML JSON、诊断
   Markdown、退出码）已被大量验证文档和截图绑定，等价改造优先。
2. **不要把 profile 参数暴露成任意表达式**（类似 `--expr 'a.b+c'`）。本项目 PLAN §6.3 已明确“不把任意
   BPF / 任意逻辑暴露给配置”，profile 同样只提供固定维度与固定 measure。
3. **不要引入 pprof 生成器之外的依赖**。already 零依赖手写 wire format；不要为省 60 行引入 protobuf runtime。
4. **不要把 profile 的“跨 run”能力用在不可比的 run 上**。没有 `workload_id`、profile 不同、采集时长不同
   的 run 之间比较，只能标 `partial`，不能当回归结论。
