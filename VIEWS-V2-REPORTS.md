# 十视图报告：真机与合成证据截图

日期：2026-12-08
用途：记录 `views_v2` 十视图在**真实生产 run** 与**合成全证据 run** 上的实际可用性，作为交付截图与
“缺证据不造数”契约的对照证据。

## 1. 两份报告

| 报告 | 证据 | 可用视图 | 截图 |
|---|---|---|---|
| A. 真实生产 run | 424,737 host spans / 610 s；真实 metrics（1,024 series）；真实 `sweep.json`；两次现场 10 s 采集做 A/B | 6/10 | `real-views.png` |
| B. 合成全证据 run | 42 host spans / 40 device 节点（6 分钟窗口）；synthetic metrics/ops/events/offcpu/otel/A-B | 9/10 | `synthetic-views.png` |

两份报告都用 `--groups views` 生成，只含 `s-views` 分区；渲染前对 HTML 做了标识符替换
（主机名/IP/容器名/服务器路径 → 占位符），原始证据未改动。

## 2. 可用性矩阵

| 视图 | 真实 run | 合成 run | 真实 run 的不可用原因 |
|---|---|---|---|
| `load_latency` | ✅ | ❌ | —（合成 run 未提供 sweep） |
| `critical_path` | ❌ | ✅ | 生产 run 没有 batch/request/trace 上下文与同窗口 device 证据 |
| `summed_delay` | ❌ | ✅ | 由 critical_path 派生 |
| `slack_cdf` | ❌ | ✅ | 由 critical_path 派生（合成 run 有 40 个节点，达到 ≥30 样本） |
| `off_cpu` | ✅ | ✅ | — |
| `operator_treemap` | ✅ | ✅ | — |
| `roofline` | ❌ | ✅ | 真实 run 没有 per-op `ops.jsonl` 与显式峰值 |
| `ab_diff` | ✅ | ✅ | — |
| `change_point` | ✅ | ✅ | —（需 ≥5 分钟 metrics；真实 run 为 10 分钟） |
| `service_topology` | ✅ | ✅ | — |

> 合成 run 的 `load_latency` 未造 sweep；真实 run 的 `critical_path`/`slack_cdf` 缺同窗口 device 证据、
> `roofline` 缺 `ops.jsonl` 与显式峰值——这些都是契约要求的“缺证据显示原因”，不是渲染失败。

## 3. 截图

### 真实生产 run（6/10 可用）

![真实 run 十视图](assets/views-v2/real-views.png)

### 合成全证据 run（9/10 可用）

![合成 run 十视图](assets/views-v2/synthetic-views.png)

## 3.1 图表渲染修正（2026-12-08）

首版截图里部分卡片只有文字、没有图，原因是两个渲染缺陷，均已修复：

1. `s-views` 分区初始 `display:none`，ECharts 在隐藏容器上初始化得到 **0 宽画布**（空白图）。
   现在先决定分区可见性，再在 `requestAnimationFrame` 里初始化图表，并在容器仍为 0 宽时回填卡片宽度。
2. `load_latency` / `off_cpu` / `operator_treemap` / `service_topology` 原先只有文字摘要，
   没有图表分支。现在十个视图都有对应的 ECharts 配置；`template_guard_test` 新增守卫，
   缺少任一视图的图表分支或退回到隐藏容器初始化都会让测试失败。

因此本目录两张截图现在与可用性矩阵一致：真实 run 6 张图、合成 run 9 张图；不可用视图只显示原因。

## 4. 复现命令

```bash
# A. 真实 run（只读；--groups views 只导出十视图分区）
cann-ebpf report \
  --input "$EVIDENCE/runs/full-600s-.../attach" \
  --sweep "$EVIDENCE/runs/sweep-live-.../sweep.json" \
  --ab-a "$EVIDENCE/runs/live-20261208T012252Z" \
  --ab-b "$EVIDENCE/runs/live2-20261208T012501Z" \
  --ab-workload-id v4-flash-live-20261208 \
  --groups views --out report-views.html

# B. 合成 run（fixture 由脚本生成，不进入仓库）
cann-ebpf report --input "$FIXTURE/A" \
  --ops "$FIXTURE/A/ops.jsonl" --events "$FIXTURE/A/events.jsonl" \
  --offcpu "$FIXTURE/A/offcpu.jsonl" --otel "$FIXTURE/A/otel.jsonl" \
  --ab-a "$FIXTURE/A" --ab-b "$FIXTURE/B" --ab-workload-id synthetic-fixed-v1 \
  --roofline-peak-tflops 400 --roofline-peak-gbps 1600 --roofline-dtype bf16 \
  --groups views --out report-synthetic.html
```

## 5. 边界

- A 的 host span / metrics / sweep / A-B 都是真实采集；B 的 spans/device/metrics 是**合成**，仅用于
  覆盖十视图的可绘制路径，不能当生产性能结论。
- `critical_path`/`slack_cdf` 的合成结果用于验证渲染与契约；生产环境要得到它，需要同一窗口内同时有
  batch/trace 上下文与 msPTI device 证据（当前生产未注入 collector）。
- `--groups views` 导出是自包含的：`ViewsV2` 已内嵌变化点序列与 A/B 差值，因此该导出会丢掉
  1k+ 条 metrics 原始序列以控制文件大小（原始 `metrics.jsonl` 不变）。
