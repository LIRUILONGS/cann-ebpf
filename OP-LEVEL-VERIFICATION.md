# op 级验证：Orinfer 性能根因（授权重启后完成）

> 执行时间：2026-12-01 23:49 – 2026-12-02 01:20（Asia/Shanghai）
> 授权：用户明确允许重启，给予 3 小时窗口
> 结论先行：**瓶颈是"每 token 的 API 调用密度"与随之而来的同步等待，不是算力、带宽或排队。**

---

## 1. 做了什么

1. **验证 systemd 重启路径**（此前从未验证过）：失败，原因是手工进程仍占用 `:8000`，
   新实例报 `Listener bind failed: Address already in use`。→ 必须先停旧进程。
2. **尝试免重启动态挂载**：`msprof --dynamic=on --pid=<pid>` 报 `no valid pid values`，
   与 CANN 9.0.1 的行为一致。**动态挂载不可用**，必须由 msprof 接管启动。
3. **msprof 接管启动**（`--task-time=l1 --aic-mode=task-based --aic-metrics=PipeUtilization`），
   在 3 并发受控负载下采集 180 秒，然后**恢复原始启动脚本并重启回正常模式**。
4. 采集期间施加的负载：274 个请求、12,967 generated tokens、71.5 tok/s、0 错误。

## 2. 关键数据（180 秒窗口，20,052,923 条 trace 事件，墙钟 279s）

| 事件 | 次数 | **每 token** | 累计耗时 (s) |
|---|---:|---:|---:|
| `aclrtMemcpyAsync` | 3,759,216 | **290** | 95.7 |
| `aclrtGetCurrentContext` | 1,997,119 | **154** | 5.9 |
| `aclrtLaunchKernelWithHostArgs` | 1,094,358 | **84** | 20.1 |
| `aclrtGetFuncBySymbol` | 980,872 | 76 | 6.3 |
| `aclrtQueryEventStatus` | 946,038 | 73 | 3.1 |
| `aclrtRecordEvent` | 690,624 | 53 | 10.8 |
| `aclmdlRICaptureGetInfo` | 575,232 | 44 | 0.3 |
| `aclrtMemsetAsync` | 108,928 | 8.4 | **50.3** |
| `aclmdlRIExecuteAsync` | 136,152 | 10.5 | 4.5 |
| `Node@launch`（图节点） | 113,472 | 8.8 | 40.9 |
| `hcom_allReduce_` | 51,056 | 3.9 | 18.2 |
| **`Runtime@EventSynchronize`** | 191,267 | 15 | **767.1** |

注：累计耗时是**跨线程相加**，会超过 279 秒墙钟；它衡量"这类调用总共占用了多少线程时间"。

## 3. 结论

### 3.1 单 token 需要约 290 次 memcpy、84 次 launch、154 次上下文查询、53 次事件记录

计算被切成极细的碎片。`aclrtGetFuncBySymbol` 每 token 76 次、`aclmdlRICaptureGetInfo` 44 次，
这些是**与计算无关的纯 host 开销**。

### 3.2 最大的时间项是"等事件"，不是"算"

`Runtime@EventSynchronize` 累计 **767 秒**，是墙钟 279 秒的 2.75 倍——在 3 并发下，
host 线程大部分时间在等设备事件。这与设备侧"所有 pipe ≤ 0.63、最忙 mte2 0.57"完全一致：
**设备在等同步，而不是在等数据或算力。**

### 3.3 清零开销超过发射开销

`aclrtMemsetAsync` 累计 **50.3 秒**，是 `aclrtLaunchKernelWithHostArgs`（20.1 秒）的 **2.5 倍**；
每 token 约 8.4 次 memset。这部分是纯粹的缓冲区清零。

### 3.4 与既有结论的关系

- **确认**：此前从 eBPF 侧测得的"每 token 约 58 次 launch"同量级（本次 84 次，含图节点与
  不同采样口径）；"host 合计 <1 核"也一致（单次调用仍便宜，问题是**次数**）。
- **推进**：此前只能说"设备在 kernel 间隙空转"，现在给出**间隙成因**：
  `EventSynchronize` 累计 767s 说明线程在等事件；290 次 memcpy/token 说明数据搬运被切碎。
- **未改变**：加并发（实测最大并发 38 < 上限 64）、扩前缀缓存（收益不确定）、调 MTP（接受率 71.7%）都不是主要杠杆。

## 4. 建议（基于新证据重排）

| # | 建议 | 依据 | 需重启 |
|---|---|---|---|
| 1 | 向服务方反馈：单 token 290 次 memcpy、8.4 次 memset、154 次 GetCurrentContext | 上述计数，属实现层面的调用密度问题 | 否（是反馈/优化诉求） |
| 2 | 优先查 `EventSynchronize` 的等待对象（是否可按流粒度合并） | 767s 累计等待，是最大单项 | 是（需改实现） |
| 3 | 评估消减 memset（缓冲区复用而非每次清零） | 50.3s 累计，2.5× 于发射 | 是 |
| 4 | 前缀缓存扩容 | 命中率 89.8% 已很高，收益依赖未测参数 | 是 |

## 5. 运维事实（必须记录）

- 期间共重启 4 次（含 2 次失败的空跑：一次是 systemd 撞端口，一次是我漏打 msprof 补丁）。
- 最终状态：**原始启动脚本已恢复**（`grep -c 'exec /opt/orinfer/bin/orinfer'` = 1），
  服务以正常模式运行，`/metrics` 200。
- **重启后外部客户端流量没有回流**：恢复后 30 秒内 generated +0、请求 0。
  服务本身健康（能接受请求），但上游不再发送。需要人工确认上游客户端/网关是否需要重连或重启。
- 60 GB profiling 原始数据已删除，磁盘回到 39G 使用量。

## 6. 复现

```bash
# 1) 备份并打补丁（容器内）
cp -a /workspace/run/start-orinfer.sh /workspace/run/start-orinfer.sh.orig-before-msprof
# 把 exec /opt/orinfer/bin/orinfer ... 换成：
# exec msprof --output=/tmp/msprof-run --task-time=l1 --aic-mode=task-based \
#      --ai-core=on --aic-metrics=PipeUtilization --ascendcl=on --runtime-api=on \
#      /opt/orinfer/bin/orinfer ...
# 2) 停旧实例（必须先停，否则端口冲突）
# 3) docker exec -d <WORKLOAD_CONTAINER> sh -c 'cd /workspace/run && exec ./start-orinfer.sh >> server-clean.log 2>&1'
# 4) 施加受控负载 180s
# 5) SIGTERM orinfer，等 msprof 导出（约 5 分钟，原始数据 60GB）
# 6) 恢复脚本并重启
```

注意：`--export` / `--analyze` 生成的 CSV 在本环境没有产出，最终是从
`mindstudio_profiler_output/msprof_*.json`（4.5 GB trace）流式解析得到本文数据。
`--storage-limit` 不接受纯数字，需带单位，建议直接不传。

---

## 7. 追加实验：memcpy 是否来自 KV host offload（已排除）

op 级数据显示每 token 数百次 memcpy，最自然的假设是 256 GB 的 `--kv-offload-mib 262144`
在每一步搬运 KV。用同一套受控负载（3 并发、约 90 秒）和 eBPF `probe_stats` 计数做 A/B：

| 配置 | tokens | tok/s | launch/token | **memcpy/token** | record/token |
|---|---:|---:|---:|---:|---:|
| `--kv-offload-mib 262144`（基线） | 5,720 | 55.7 | 154.9 | **768.5** | 116.4 |
| `--kv-offload-mib 8192`（变体） | 5,773 | 56.4 | 152.3 | **735.2** | 115.8 |
| 变化 | +0.9% | +1.3% | −1.7% | **−4.3%** | −0.5% |

**结论：KV host offload 不是 memcpy 的来源。** 把 offload 缩小 32 倍后，每 token 的 memcpy
只降 4.3%，吞吐基本不变。数百次 memcpy 更可能来自算子实现本身的数据准备（权重/激活/掩码搬运），
而不是 offload 换页。

一并排除的还有：扩 offload 不是优化方向；此前"offload 带宽 8.35 GB/60s 非瓶颈"的判断得到独立印证。

### 一个操作教训

变体实验的恢复脚本第一版**没有先停变体实例**就启动，端口被旧实例占用，健康检查打到了旧进程上，
表现为"5 秒就绪"的假象。已修正为：先停实例 → 校验端口释放 → 从备份启动 → 校验脚本与备份一致。
最终状态：`script == backup`、`--kv-offload-mib 262144`、`/metrics` 200。

---

## 8. 修正：等待发生在哪个符号，取决于负载

前面第 2/3 节的 767 秒来自 `Runtime@EventSynchronize`——那是**3 并发合成负载 + msprof 接管**下的形态。
同一服务在真实流量下再采一次（80 秒，只读 attach），看到的完全不同：

| 符号 | 3 并发合成负载 | 真实流量（80s） |
|---|---:|---:|
| `Runtime@EventSynchronize` | 767 s（累计） | — |
| `rtEventSynchronize` | 出现 | **0** |
| `rtStreamSynchronize` | — | **0** |
| `rtsEventSynchronize` | — | **0** |
| `rtsStreamSynchronize` | — | **0** |
| `aclrtSynchronizeStreamWithTimeout` | — | **9,671 次（≈121/s）** |
| `aclrtMemsetAsync` | 108,928 次 | **5,353 次** |

（`rt*`/`rts*` 的 0 由 bpftrace 独立复核，不是探针没挂上。）

**结论怎么修正**：

- **仍然成立**：主机线程主要阻塞在同步调用里、设备因此空转——两个负载下都是这个机制。
- **需要修正**：把 `EventSynchronize` 当成生产常态是错的。真实流量走的是
  `aclrtSynchronizeStreamWithTimeout`；合成负载走的是事件等待。
- **对工具的含义**：只挂一个符号名会漏。`sync_wait` 组现在覆盖
  `rtEventSynchronize`、`rtStreamSynchronize`、`rtsEventSynchronize`、`rtsStreamSynchronize`，
  加上原有的 `aclrtSynchronizeStreamWithTimeout`，整个家族都能看到。

同样地，第 4 节的建议 #2（"查 EventSynchronize 的等待对象"）应改成"查同步等待的实现路径"，
因为生产上真正的热点是流同步，不是事件同步。