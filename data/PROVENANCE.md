# docs/data 数据来源与处理说明

本目录是站点与观测报告页使用的**真实 run 数据快照**，用于离线、可复现地渲染图表。不是 mock，也不是演示占位。

## 1. 来源 run

| 项 | 值 |
|---|---|
| run id | `orinfer-20261127T195542.140511144Z` |
| 主机 | `<TARGET_HOST>` |
| 内核 | `5.10.0-136.108.0.188.31.oe2203sp1.bclinux.aarch64` |
| CANN | 9.2.0 |
| 工具版本 | 0.6.0-m2 |
| 目标进程 | PID 2796550（Orinfer，单进程） |
| 窗口 | 610.217 s（2026-11-28 03:55:42 → 04:05:53 +08:00） |
| host span | 424,737 条，dropped 0 |
| 设备 | 8 × Ascend 910B2 |

原始产物目录：`.analysis/full-600s-20261127T1955Z/attach/`

```text
spans.jsonl       271,567,388 B   424,737 条 host span
metrics.jsonl   1,940,829,994 B   DCMI / HCCS / 驱动 / procfs / Prometheus
summary.json          5,161 B      函数、类别、总数汇总
manifest.json         2,488 B      run 元数据
stacks/stacks.folded  446,574 B    61,053 samples / 1,560 unique stacks
```

## 2. 生成链路

```text
runs/.../attach/{spans,metrics}.jsonl
  → cann-ebpf report（2026-11-28 23:22）
  → .analysis/full-report-10m/data/*.json
  → 原样复制、冻结到 docs/data/（站点不再依赖 .analysis）
```

`docs/data/manifest.json` 对应报告目录里的 `_manifest.json`。

## 3. DCMI / HCCS 时间轴重建（2026-11-30）

报告生成时，DCMI / HCCS 会被重排到一条聚合时间栅格上，并对缺失点做**前向填充**，导致 x 轴与真实采样时刻有约 7 s 偏差。为保证对外报告的时间精度，`m-*.json` 与 `h-*.json` 已用原始 `metrics.jsonl` 重建：

- 时间：`t = (mono_ns - 首条指标 mono_ns) / 1e9`，保留 0.1 s；
- DCMI：每个 device 每个时刻取一条值，不再前向填充；
- HCCS：同一 device、同一时刻的多条 lane 按规则聚合
  - `tx/rx_bytes_total`、`tx/rx_packets_total`、`retry_total`、`error_total`：**求和**
  - `link_speed`：**取最大值**
  - `healthy`：**取最小值**
- 重建后 HCCS 数值与报告原值逐点一致；DCMI 原报告值是新序列的子序列（即原值为前向填充结果），新序列点更多、时间更准。

## 4. 文件分组与 schema

| 前缀 | 分组 | schema |
|---|---|---|
| `spans-*` / `v-*` / `stacks.json` | host span、off-CPU、火焰图 | 报告聚合结构，见各文件字段 |
| `m-*` | DCMI，8 卡 | `{metric,label,block,unit,source,t[],series{"NPU-n":[]}}` |
| `h-*` | HCCS，8 卡 | 同上；HCCS 已按卡聚合 |
| `p-*` | 进程（procfs） | `{metric,t[],v[]}` |
| `s-*` | 主机（procfs / PSI） | `{metric,t[],v[]}` |
| `o-*` | Orinfer（Prometheus） | `{metric,t[],v[]}` |
| `d-*` | 驱动层（kprobe） | `{group,title,symbols,metrics{...}}` |

## 5. 抽样与截断（必须知道）

| 文件 | 全量 | 文件内 | 说明 |
|---|---|---|---|
| `spans-scatter.json` | 424,737 | `n_shown=6,027` | 控制体积抽样，`n_total` 保留全量 |
| `v-offcpu.json` | 423,681 | `shown_rows=1,625` | `truncated: true` |
| `d-*.json` | 时间序列 | 每 handler 1 个 ~300 s 快照 | 驱动图是快照条形图，不是时间曲线 |
| `spans-band.json` | 424,737 | 60 个时间桶 | 每桶计算分位数 |
| `spans-heatmap.json` | 424,737 | 12 函数 × 60 桶 | 空格 = 无采样，不是 0 |

## 6. 已知差异

`.analysis/full-report-10m/data/` 在 2026-11-29 00:50–00:54 被重新生成过，重采样方式与 `docs/data` 不同（源数据使用最近邻/均匀 `0,10,20…` 栅格，`docs/data` 使用原始采样时刻）。直接逐文件 diff 会对不上，**请以 `docs/data` 为准**；它与 `full-600s` 的原始 `metrics.jsonl` 值序列一致。

## 7. 校验样例

| 指标 | 原始 `metrics.jsonl` | `docs/data` |
|---|---|---|
| `proc_cpu_user_seconds` 前 4 点 | 432801.2 / 432823.41 / 432847.99 / 432876.69 | 完全一致 |
| `npu_power_watts` NPU-0 前 4 点 | 108.9 / 136 / 116.3 / 125.3 | 完全一致 |
| `npu_aicore_utilization_ratio` NPU-0 前 4 点 | 0 / 0.15 / 0 / 0.24 | 完全一致 |
| `npu_hccs_link_speed` | 224 | 224 |
| `npu_ioctl_total` @~300 s | trs 1272→1284，drv 944→972，hdcdrv 418→426 | 快照 1284 / 972 / 426 |
| span 汇总 | 424,737 条，37,136,186,257 ns | 424,737 条，37,136.186 ms |

## 8. 复现

```bash
cann-ebpf report \
  --input runs/orinfer-20261127T195542 \
  --stacks runs/stacks-20261127T1955Z \
  --out runs/report
```

DCMI / HCCS 精确时间轴重建脚本未入库（一次性处理）；如需重现，按第 3 节规则从 `metrics.jsonl` 重新聚合并保留 0.1 s 时间精度。
