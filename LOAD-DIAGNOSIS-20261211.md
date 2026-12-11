# 高并发现场诊断（2026-12-11，vLLM DeepSeek-V4-Flash / 8×910B2）

性质：只读诊断。采集期间服务 `vllm-ds4-8905` 保持 active、`/health` 200、uprobe 残留 0、`dropped_events=0`。

## 1. 现场

| 项 | 值 |
|---|---|
| 时间 | 2026-12-11 14:45（UTC+8），窗口 30 s |
| 运行中 / 排队 | `running=32`（= `--max-num-seqs 32` 上限）/ `waiting=14~16`，全部 `reason=capacity` |
| preemptions | 窗口内 0 |
| HBM | 61.4 / 65.5 GB（93.8%），KV cache 26%~60% |
| 设备 | AICore 均值 8.5%~20.2%，峰值 17%~44%；功耗 123~138 W；温度 45~47 °C |

## 2. 关键结论

**确定：**

1. **并发槽位打满**：running 恒定在 32，waiting 长期 14~16，排队原因是 capacity，不是 KV 抢占。
2. **延迟主要来自 decode**：窗口 e2e 均值 102.8 s ≈ 排队 31.3 s + prefill 1.7 s + **decode 69.4 s**；
   单 token 间隔窗口均值 **0.40 s**（≈2.5 个 step/s），吞吐 155 gen tok/s、0.38 req/s。
3. **请求是长上下文**：prompt token 生命周期 p50 **20k**、p90 **50k**。
4. **设备不是算力瓶颈**：AICore 8%~20%、功耗 ~130 W、温度 <50 °C。
5. **host 没有卡在驱动**：10 s 内核栈中 ioctl/driver 仅 3.6%；主要是 scheduler 34%、futex 13%、
   `pselect6/hrtimer` 11%、`sched_yield`、`eventfd_write`。每个 worker 进程约 170%~235% 单核 CPU。

**推断（缺设备时间线，不能定论）：**

- 400 ms/token + AICore 很低 + HBM 93.8% 已用，最符合 **decode 阶段的 KV/HBM 访存受限**：32 条序列 ×
  2 万~5 万上下文，每步读取的 KV 极大。
- 排队是“长 decode（≈100 s/请求）+ 32 槽位”共同结果；入口速率高于 0.38 req/s 就会持续积压。

**当前工具无法判定：**

- 没有 msPTI/设备时间线，不能把耗时精确归到 kernel / HCCL / 通信；AICore 低可能是访存，也可能是
  通信等待。
- vLLM 走 graph 全图执行，host 侧看不到 submit/kernel launch（诊断 `no_submit_observed`）。
- DCMI probe 未安装，拿不到 HBM 带宽利用率；off-CPU 采样仅 38/25,152 条 → 同步调用期间线程基本不睡
  （自旋/短等），所以 `blocking_unknown` 是事实而非探针失败。

## 3. 建议

**立即：**
1. 核对业务所需上下文长度与 `--max-model-len`；长上下文是当前成本主因。
2. 评估启用 prefix caching（当前 `--no-enable-prefix-caching`，命中率 0）。
3. 不要盲目提高 `max-num-seqs`：HBM 93.8%、KV 26%~60%，有 OOM/抢占风险。
4. 做并发梯度 A/B（8 / 16 / 32，同时长）：若单 token 延迟随并发明显上升，可判定带宽/批处理争用。

**维护窗口/额外采集：**
5. 注入 msPTI collector，取 kernel/memcpy/HCCL 时间线；
6. 安装 DCMI probe，补 HBM 带宽与更细频率/功耗；
7. 若怀疑 EP/HCCL，执行 `sample --hccs` 看链路流量/retry/error。

## 4. 图

### 并发总览（running/waiting/KV、host span 并行度、延迟拆解、AICore、8 worker 时间线）

![并发诊断总览](assets/load-20261211/dashboard.png)

### 工具生成的 runtime 分组报告（vLLM 并发/延迟指标矩阵）

![runtime 分组报告](assets/load-20261211/runtime-report.png)

## 5. 证据与复现

服务器（占位符路径）：

```text
$DELIVERY/runs/load-20261211T064534Z/        # spans.jsonl(25,152) / metrics.jsonl(4,158 点) / hardware.jsonl / profile.json
$DELIVERY/results/diag-load/diagnose.json    # cann-ebpf diagnose
$DELIVERY/results/load-report/runtime.html   # --groups runtime
$DELIVERY/results/load-report/host.html      # --groups host（8 worker 时间线，5 MB）
$DELIVERY/results/load-report/full.html      # 完整报告
$DELIVERY/results/stacks2-*/stacks.folded   # 10 s 内核栈（1,309 样本）
```

复现：

```bash
cann-ebpf attach --pid auto --profile vllm-ascend --duration 30s \
  --blocking on --hardware on --metrics auto \
  --prometheus vllm=http://127.0.0.1:8905/metrics --no-context --output <run>
cann-ebpf report --input <run> --groups runtime --out runtime.html
cann-ebpf report --input <run> --groups host --out host.html
cann-ebpf diagnose --input <run> --json --out diagnose.json
```
