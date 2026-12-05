# 变更说明：Orinfer 可观测性工具（本轮）

> 时间段：本轮排查 Orinfer 性能问题过程中所做的工具、报告与文档变更。
> 约束：**全程只做只读采集，未重启、未停止生产服务**。
> 生产环境：<TARGET_HOST> / openEuler aarch64 / 8×910B2 / CANN 9.2.0 / `<WORKLOAD_CONTAINER>`。

## 0. 一句话概括

为回答"8 卡推理服务为什么显存满、算力空转"，工具被补强了两处能力（**真实调用计数**、
**设备侧 pipe 利用率**）与五条**判定规则**，报告补了四个区块；同时在过程中修掉 8 个
会导致"静默零命中 / 静默丢数据"的缺陷。**性能最终验证仍需重启，尚未执行。**

---

## 1. 采集层变更

### 1.1 memcpy 的字节数与方向

`aclrtMemcpyAsync` / `rtMemcpyAsync` 原先只记录耗时，不知道搬了多少、往哪个方向搬。
现在在 BPF entry 读 arm64 寄存器：

- `x3` = count（字节数）
- `x4` = `aclrtMemcpyKind`（0=h2h, 1=h2d, 2=d2h, 3=d2d）

`span_event` 增加 `size/kind` 字段；Go 侧 `runlog.Span` 增加 `size_bytes` / `memcpy_kind`，
**都是指针**，以区分"没采到"与"确实 0 字节"。

实测样例（60 秒，全采样）：

| 方向 | 次数 | 字节 | host 耗时 |
|---|---:|---:|---:|
| h2d | 279,456 | 5.59 GB | 4,999 ms |
| d2h | 37,728 | 8.35 GB | 625 ms |
| d2d | 26,128 | 9.76 GB | 476 ms |

单次大小中位 **1.8 KB**，p90 64 KB —— 拷贝是**细碎且延迟受限**的，不是带宽受限。

### 1.2 真实调用计数（`probe_stats.json`）

`submit` 探针在 profile 里是 `sample_rate: 64` + `min_duration_us: 500`，
导致 **215 万次调用只产出 2 条 span**。仅看 span 会把"忙碌"误判成"空闲"。

新增每次 run 输出 `probe_stats.json`（schema `cann.probe_stats.v1`），按函数记录
`entries / exits / emitted / filtered / disabled / ringbuf_lost`。
`entries` 在探针内计数，**不受采样与耗时过滤影响**。

### 1.3 覆盖真实发射路径的探针

新增 4 个探针（ID 38–41），对应 Orinfer `--graph full` 实际使用的发射 API：

| 函数 | 作用 |
|---|---|
| `aclrtLaunchKernelWithHostArgs` | 实测主发射路径（24k 次/秒） |
| `rtsLaunchKernelWithHostArgs` | 同一调用的下层封装 |
| `aclmdlRIExecuteAsync` | 图执行 |
| `rtModelExecute` | 模型执行 |

### 1.4 HCCS 计数器复位可见

发现 `npu-smi -t hccs` 的 lane 计数会**被清零后从 0 重新累加**（实测 95 秒内
40 次 / 504 个 lane 采样，约 8%，字节与包成对出现）。新增
`npu_hccs_counter_reset_total{device,lane,metric}`，原始计数照常输出、不做修正。

> 注：最初怀疑是 lane 序号错位，实测**否证**——9 个数组长度恒为 7、
> `link lane list` 全为 `1111`、复位后单调回升不回原值。

---

## 2. 判定规则（diagnose / analytics）

| 判定 | 触发条件 | 严重度/置信 | 备注 |
|---|---|---|---|
| `memcpy_dominated` | memcpy 占 host API 总耗时 > 50% | warn / 0.7 | 带方向与字节数证据 |
| `handle_churn` | stream/event 创建销毁 > 50 次/秒 | warn / 0.6 | 实测生产 510 次/秒 |
| `no_submit_observed` | 窗口内无 submit 类调用 | info / 0.5 | **明确写成"未观察到"而非"没发生"** |
| `launch_storm` | 提交速率 > 5,000 次/秒 | warn / 0.75 | 取 `aclrt*`/`rts*` 中较忙的一层，不相加 |
| `device_pipes_underutilized` | 最忙 pipe < 0.70 且 ≥3 个 pipe 族 | warn / 0.5 | 带三条反证 |
| `engine_stalled` | `running>0` 且 ≥15s 内 token 不增长 | critical / high | 带 prefill/长请求反证 |

`device_pipes_underutilized` 的存在理由：**"mte2 是最忙的 pipe"与"mte2 是瓶颈"在表格里
长得一样，结论却相反**。必须靠"所有 pipe 都低"来区分。

---

## 3. 命令行新增

### 3.1 `cann-ebpf compare`

按**速率**对比两次 run，而非条目数（两次 run 时长不会相同）：

```bash
cann-ebpf compare --baseline /tmp/a-run --candidate /tmp/b-run \
  --baseline-metrics /tmp/a-met --candidate-metrics /tmp/b-met
```

输出 `launch/s`、`collective/s`、`memcpy/s`、`handle churn/s`、`tokens/s`、
`launches per token`，附基线与候选倍率。

两个刻意的设计：

- 展示 **`launches per token`**（≈58）而不是 `tokens per launch`（0.017）——后者显示成
  0.01/0.00，读不出信息。
- 两次 run 的 token 速率相差超 0.8–1.25 倍时**打印提醒**：per-token 是除以速率的派生量，
  负载不同不可直接比。实测同配置 60 vs 154 tok/s 时该值从 456 变到 80，差异纯由负载造成。

---

## 4. 报告（HTML）变更

`template.html` 在此期间被重写为新版式，随之出现两处退步，本次一并修复：

| 问题 | 后果 | 处理 |
|---|---|---|
| 判定从未渲染 | 报告只有图、没有结论 | `Data.Verdicts` + 顶部"判定"区块（含证据与反证） |
| 指标分组由硬编码来源正则驱动 | `msprof` / `platform` 无匹配 → **整段静默丢弃** | 新增两个分组规格 |

新增/恢复的四个区块：

1. **判定** —— diagnose 结论，与命令行一致
2. **提交路径** —— `probe_stats` 的函数调用次数与速率（并说明 span 条数不能替代）
3. **AI Core 逐核（msprof）** —— cube 流水 / 取指 / vector core
4. **平台版本** —— driver/firmware/ascendhal/kernel 版本矩阵

另外把 npu-smi 的扩展指标（ECC / PCIe / 温度 / 拓扑 / 进程显存）从"链路错误"
子类中拆出，避免归类失真。

---

## 5. 修掉的 8 个缺陷（按发现顺序）

| # | 缺陷 | 影响 | 修复 |
|---|---|---|---|
| 1 | `libraryMarkers` 缺 `libacl_rt.so` | CANN 9.2 把 `aclrt*` 实现放这里，探针挂在永不调用的再导出上 → **发射零命中** | 补 marker 与 glob |
| 2 | 同一符号只挂第一个导出库 | 命中取决于排序，失败静默 | 所有导出库都挂 + 重名告警 |
| 3 | profile `symbol_overrides` 是白名单 | 只加 `supportedFunctions` 不挂 | 补 4 个发射函数 |
| 4 | span 采样掩盖规模 | 215 万次调用 → 2 条 span | `probe_stats.json` |
| 5 | 报告按来源"从头砍" | driver 7502 条吃满预算，msprof 全被截掉 | 按来源公平截断 |
| 6 | 报告未折叠 driver 的 tid/fd | 序列数爆炸（9898） | 折叠后 2781，零截断 |
| 7 | Prometheus 导出丢 device 标签 | 8 卡塌成 1 条序列 | 并入 label |
| 8 | `npu_task_done_total` 容易被误用 | 它只统计 **DMA 完成**，不含计算任务 | 文档明确边界，不用它推断队列排空 |

---

## 6. 新增脚本

| 脚本 | 用途 | 安全性 |
|---|---|---|
| `scripts/smoke-orinfer.sh` | 端到端只读自检（7 项） | 只读 |
| `scripts/ab-orinfer.sh` | 单变量 A/B 剧本 | **三道闸**：`--yes` + `AB_AUTHORIZED=1` + 交互确认；未授权 `exit 3`，零副作用 |
| `scripts/verify-idle-windows.sh` | 复核"零 token 窗口占比"并与并发一并输出 | 只读 |

---

## 7. 文档

| 文档 | 内容 |
|---|---|
| `README.md` | 架构图；**完整案例**（现象、证据链、结论、被推翻的假设、观测边界） |
| `docs/ARCHITECTURE.md` | 分层架构 + 逐条对应代码的"为什么还像 Demo" |
| `docs/RUNBOOK-orinfer-profiling.md` | 重启验证三方案（基线重启 / msprof op 级 / 配置 A/B）+ 回滚 + 产物清单 |

README 的案例保留了 **4 次自我修正**，因为过程本身是方法论的记录：

1. "每 token 58 次 launch 太多" → 未验证单次成本
2. "事件记录 1.87 ms 吃掉 8 核" → **慢尾样本偏差**，全采样后推翻（host 合计 <1 核）
3. "访存受限" → 多窗口对照后改为"整体空转"
4. "55% 时间空转" → **复测仅 10%**，与并发强相关

---

## 8. 验证证据

| 项 | 结果 |
|---|---|
| 端到端自检 `scripts/smoke-orinfer.sh` | **9/9 PASS** |
| 其中：新发射探针命中 | `rts…=856,887` / `aclrt…=861,875` / `aclmdlRIExecuteAsync=16,691` / `rtModelExecute=8,340`（60s） |
| 报告脚本语法 | 两个 `<script>` 块 `node --check` 均 0 |
| 报告生成检查 | 8 项存在性检查全 PASS |
| `internal/report` 测试 | 全绿（含新增 2 个回归测试） |
| `gofmt` / `go vet` / `GOOS=linux GOARCH=arm64 go build` | 全部通过 |
| 生产影响 | 未重启、未停止；orinfer 连续运行 2 天 19 小时 |

测试失败说明：`TestParseStacksCommandDefaults`、`TestWriteAndLoadRun` 为**既有的
Windows-only 失败**（路径分隔符、文件权限 666/644），与本次改动无关。

---

## 9. 关键测量数据（供复核）

| 指标 | 数值 | 说明 |
|---|---|---|
| host API 总占用 | **0.90 核**（192 核机器） | 全采样 65s / 407 万 span |
| `aclrtLaunchKernelWithHostArgs` | 19.0 µs/次均值 | 发射本身很便宜 |
| `HcclAllGather` | 88.1 µs/次均值 | |
| `aclrtRecordEvent` | 12.1 µs/次均值 | |
| Cube `mac_ratio` | 0.128 | 计算时间占比低 |
| Cube `mte2_ratio` | 0.624 | 搬入占比高 |
| Vector `memory_bound` | 2.10 均值 / 3.56 最大 | |
| 吞吐与 pipe 关系 | 吞吐差 23 倍，mac/mte2 几乎不变 | 排除 batch 假设 |
| MTP 接受率 | 71.5% | 投机解码正常 |
| KV offload | 常驻 274 GB，d2h 仅 8.35 GB/60s | 非主因 |
| 硬件错误 | 8 卡 ECC/PCIe/HCCS 全 0 | 排除硬件 |

---

## 10. 未完成（需授权重启）

**目的**：拿到 op 级时间线，回答"kernel 间隙有多长、卡在哪个算子"。
主机侧**看不到计算任务完成时间线**（`npu_task_done_total` 只覆盖 DMA），
因此必须由 `msprof` application profiling 接管进程。

已排除（不必再试）：MTP 空转、KV offload 带宽、硬件错误、batch 过小、
host 提交饱和、驱动批处理失效。

步骤与回滚见 `docs/RUNBOOK-orinfer-profiling.md`。**未获授权前不会执行。**

---

## 11. 提交清单（本次改动）

```
14b3116 feat(report): render verdicts, submission path and the msprof panels
357c821 test(docs): make the idle-window claim re-checkable
3ce5f82 docs(readme): pin the zero-token claim to its load condition
2dc7f3d test(tools): add a read-only end-to-end smoke check
58e6c19 docs: add the restart-gated verification runbook
0a4923c docs(readme): record the host-side observability boundary for device completion
d8e0ae5 feat(analytics): flag a device that is busy on no pipe at all
3c91f35 docs(readme): flag the 58-launch figure as traffic shape, not cost
4d24718 docs(readme): exclude batch size as the cause via load-varied msprof sampling
b219211 docs(readme): replace the wrong cost claim with full-sampling and msprof evidence
a850809 docs(readme): correct the root cause to event and collective latency
611d206 feat(compare): show launches per token and warn on load mismatch
e6cf776 feat(compare): add rate-normalised A/B comparison; stage the restart harness
dcf6ef2 docs(readme): correct the case study with MTP, KV-offload and copy-granularity data
336ab30 feat(diagnose): report launch_storm from true probe counters; document the case
9415fd3 fix(probes): cover the real launch path and count calls, not just sampled spans
d2104a1 feat(observe): capture memcpy bytes/direction and add workload-shape verdicts
```

另有两个非本次改动的提交进入同一分支：`869770e`（报告版式重写）与 `eb0864b`（发布重生成的报告），
本次是在其之上做兼容修复，未修改其内容。
