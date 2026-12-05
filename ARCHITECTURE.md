# 当前架构（截至 cf080c9 / 4f1917b）

> 本文描述**代码里实际存在的东西**，不写计划。数据流按一次 run 的生命周期组织。
> 规模：Go 约 26k 行（测试约 11k 行，77 个测试文件），4 个直接依赖。

## 1. 总览

```mermaid
flowchart TB
  subgraph L1["采集层（进程内，一次性）"]
    direction TB
    A1["host eBPF uprobe<br/>37 个 CANN ACL/HCCL 函数<br/>entry/exit 配对 → span"]
    A2["驱动 kprobe<br/>32 个探针（ioctl/HDC/DMA/门铃/SVM）<br/>map 聚合 → counter/histogram"]
    A3["tracepoint<br/>ioctl cmd·fd / mmap / futex / sched"]
    A4["perf_event<br/>software cpu-clock 采样 → folded 栈"]
    B1["npu-smi<br/>info / -t ext / hccs / sensors / topo / proc-mem"]
    B2["DCMI helper<br/>dcmi_probe 子进程"]
    B3["msprof<br/>system profiling（docker exec 进容器）"]
    B4["procfs / sysfs<br/>进程 / cgroup / 主机"]
    B5["Prometheus scrape<br/>Orinfer /metrics"]
  end

  subgraph L2["归约层（进程内）"]
    C1["Point<br/>schema=cann.metrics.v1<br/>source · device · labels · value/histogram"]
    C2["runlog.Span<br/>schema=cann.span.v1"]
    C3["hardware.Sample<br/>schema=cann.hardware.v1"]
  end

  subgraph L3["存储层（文件系统，无索引）"]
    D1[("runs/&lt;run-id&gt;/<br/>manifest.json<br/>spans.jsonl<br/>metrics.jsonl<br/>device.jsonl<br/>pidmap.json")]
    D2[("stacks.folded")]
  end

  subgraph L4["分析层（每次全量重算）"]
    E1["diagnose.Build<br/>spans → Report + verdicts + unknowns"]
    E2["report.BuildWithMetrics<br/>spans+metrics+device+stacks → Data"]
    E3["analytics.Aggregate<br/>metrics → 窗口分位/速率 → cann.observation.v1"]
    E4["export.Render / RenderMetrics<br/>→ Prometheus 文本"]
  end

  subgraph L5["输出层"]
    F1["单文件 HTML<br/>数据内嵌，几 MB"]
    F2["Prometheus /metrics<br/>+ /healthz"]
    F3["CSV / JSON"]
    F4["folded 栈"]
  end

  A1 --> C2
  A2 --> C1
  A3 --> A2
  A3 --> A1
  A4 --> D2
  B1 --> C3
  B2 --> C3
  B3 --> C1
  B4 --> C1
  B5 --> C1
  C3 --> C1
  C1 --> D1
  C2 --> D1
  D2 --> E2
  D1 --> E1
  D1 --> E2
  D1 --> E3
  D1 --> E4
  E1 --> E4
  E2 --> F1
  E3 --> F3
  E4 --> F2
  D2 --> F4
```

## 2. 命令行入口（14 个子命令，各自独立）

| 阶段 | 命令 | 作用 |
|---|---|---|
| 探测 | `discover` / `preflight` / `pids` | 找目标进程、检查内核能力、打印 PID |
| 采集 | `attach` / `attach-tracefs` / `trace` / `stacks` / `sample` | 写 run 目录 |
| 分析 | `diagnose` | spans → 结论（markdown/json） |
| 渲染 | `report` / `report-once` | run → 单文件 HTML |
| 转换 | `analytics` / `metrics` | run → CSV/JSON 或 Prometheus |
| 维护 | `validate` / `version` | 配置校验、版本 |

每个命令都是一次性进程：**跑完即退出，run 之间无状态**。

## 3. 关键接口

```go
// 指标采集器：12 个实现，各自独立节奏
type Source interface {
    Name() string
    Interval() time.Duration
    Timeout() time.Duration
    Collect(ctx context.Context) ([]Point, []string, error)
}
```

数据契约（三套并行，无统一入口）：

- `cann.manifest.v1` / `cann.span.v1` / `cann.metrics.v1` / `cann.hardware.v1` / `cann.device.v1`
- `cann.observation.v1`（新增的窗口聚合层）

## 4. 部署面

- 二进制：静态编译，零依赖；`deploy/` 有 systemd unit、timer、install/upgrade/uninstall 脚本、Grafana 面板、Prometheus 规则
- 观测面：`metrics --listen` 暴露 `/metrics` 与 `/healthz`
- 结论：**采集与渲染都能跑，但没有任何"长期运行"的编排能力**

## 5. 为什么仍然像 Demo（逐条对应代码）

| # | 现象 | 代码证据 | 生产级缺口 |
|---|---|---|---|
| 1 | 没有服务形态 | 14 个子命令，跑完退出；唯一常驻是 `metrics --listen`，只有 `/metrics` 和 `/healthz` | 无调度、无重试、无 run 生命周期管理、无 API |
| 2 | 存储就是文件系统 | `runs/<id>/*.jsonl`，`diagnose.Load` / `LoadMetrics` 把文件整个读进内存 | 无索引、无保留策略、无压缩、无清理；数据量一大就 OOM |
| 3 | 报告是渲染终点 | `report.Render` 把 `Data` 序列化内嵌进 HTML（几 MB 单文件） | 无法下钻查询、无法增量更新、无法跨 run 对比 |
| 4 | **两套聚合逻辑并存** | `report.LoadMetrics` 自己做降采样与 histogram 分位；`analytics.Aggregate` 另做窗口聚合 | 口径可能漂移；`cann.observation.v1` 目前没有消费者，是"半接线"状态 |
| 5 | 单机单次 | manifest 无集群/节点概念；`sample` 绑定一个 host | 多机聚合、跨节点关联均缺失 |
| 6 | 错误只进 warnings 数组 | 各 `Collect` 返回 `[]string` 警告，最后只出现在 HTML 底部 | 无采集器健康度聚合视图、无自愈、无告警联动 |
| 7 | 配置多头 | flag + `profiles/*.yaml` + 环境变量（`CANN_DCMI_PROBE`）+ docker 容器名 | 无统一配置层与校验闭环 |
| 8 | 时钟三域并存 | mono / wall / device 三套时间戳，跨域对齐靠启发式 | 无同步保证，跨机不可比 |
| 9 | 测试以单测为主 | 77 个测试文件、约 11k 行；CI 只有 pages/release，无真机 e2e、无跨版本契约测试 | 回归靠人 |
| 10 | 权限无模型 | 需要 root 或 CAP_BPF/CAP_PERFMON，代码里没有最小权限声明与审计 | 多租户、审计、合规均未覆盖 |
| 11 | 部署脚本未验证 | `deploy/install.sh` 等存在，但从未在真机跑通安装/升级/回滚 | 装机即用不成立 |

## 6. 结论

采集能力已经不弱（host eBPF + 驱动 kprobe + DCMI/HCCS + msprof + procfs，12 个数据源），
**短板在"上面半层"**：没有常驻编排、没有可查询的存储、没有统一的数据模型消费者、
报告仍是"一次算完画成图"。

把它从 Demo 变成产品，缺的不是再加探针，而是：

1. 统一数据模型并让 report 也走它（消除第 4 条的双口径）；
2. 引入可查询存储（Parquet/DuckDB 或 Prometheus remote-write）；
3. 一个常驻 agent：调度采集、管理 run 生命周期、暴露状态；
4. 采集器健康度与自愈（第 6 条）；
5. 真机 e2e 与版本兼容矩阵的执行点（第 9、11 条）。
