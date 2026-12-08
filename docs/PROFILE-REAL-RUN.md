# `profile` / `profile diff` 真机验证报告

日期：2026-12-08
目的：在真实 Ascend 910B2 生产环境验证跨 run 语义 profile（P0）与跨 run 差分（P1-3），并交付可复现证据。
性质：只读证据分析 + 已授权的短时只读 attach；未重启、未注入、未修改任何目标服务与原始证据。

> 合并说明：本报告的证据由功能分支（0.7.0 基线，二进制 `35ccf6da…91bf5`）采集。合入 0.8.0 主线后，
> 用同一份 `$EVIDENCE/full1` 证据重跑，`total=85,662,326,762 ns / ops=1,063,565` 与本报告完全一致；
> 二进制 SHA 见 `docs/ARCHITECTURE-OPTIMIZATION.md` 的交付说明。

## 1. 环境

| 项 | 值 |
|---|---|
| 主机 | `root@<TARGET_IP>`（`<TARGET_HOST>`） |
| 系统 | BigCloud Enterprise Linux 22.10U1（openEuler 系） |
| 内核 | `5.10.0-136.108.0.188.31.oe2203sp1.bclinux.aarch64` |
| CPU / 内存 | 192 vCPU / 2,014 GiB |
| NPU | 8 × Ascend 910B2，单卡 64 GB HBM，`npu-smi 25.2.1`，8 卡 Health OK |
| 在线服务 | `vllm-ds4-8905.service`（DeepSeek V4 Flash，`127.0.0.1:8905`，active） |
| 磁盘 | `/` 439G（12% used），`/data` 3.0T（83% used，剩 530G） |

## 2. 交付物

| 项 | 路径 / 值 |
|---|---|
| 二进制 | `$DELIVERY/bin/cann-ebpf`（16,310,856 bytes） |
| SHA-256 | `35ccf6daec1d8e4ef4ae9465b197a0953e29cd4705cae4230fd96b599f191bf5` |
| 版本 | `cann-ebpf 0.7.0 linux/arm64` |
| profiles / configs | `$DELIVERY/profiles/`、`$DELIVERY/configs/base.yaml` |
| 现场采集的 run | `$DELIVERY/runs/{live,live2,live3,final}-20261208T*` |
| 测试产物 | `$DELIVERY/results/`（每个用例的 JSON/pprof 与 `canonical.json`） |

该二进制由提交源码 `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -buildvcs=false -trimpath`
构建；连续两次构建 SHA-256 相同（可复现），部署副本与本地构建哈希一致。

机器可读汇总（本报告数字均取自该文件）：

```json
{
  "binary_sha256": "35ccf6da...91bf5",
  "t1_big_wall":   {"ops": 1063565, "measured_ops": 1063565, "total": 85662326762, "paths": 17, "elapsed_s": 49.76, "max_rss_kb": 23472},
  "t3_device":     {"ops": 173303, "measured_ops": 173303, "total": 42758604684, "paths": 1472},
  "t4_offcpu_live": {"ops": 1523, "measured_ops": 1496, "unmeasured_ops": 27, "total": 188918329},
  "t4_offcpu_off":  {"ops": 67928, "measured_ops": 0, "unmeasured_ops": 67928, "total": 0},
  "t6b_crossrun":  {"ops": 781558, "total": 68234868413, "n_runs": 3},
  "t7a_diff":      {"baseline_total": 9884380785, "candidate_total": 10485460844, "delta": 601080059, "delta_pct": 6.08},
  "t10_live_diff": {"baseline_total": 15773517627, "candidate_total": 16994492332, "delta": 1220974705, "delta_pct": 7.74}
}
```

## 3. 安全边界与现场检查

四次现场 attach（10 秒、`--blocking on`）前后状态：

| 检查项 | 四次采集前 | 四次采集后 |
|---|---|---|
| `GET /health` | 200 | 200 |
| `systemctl is-active vllm-ds4-8905` | active | active |
| `/sys/kernel/tracing/uprobe_events` 行数 | 0 | 0 |
| 残留 `cann-ebpf` 进程 | 0 | 0 |
| ringbuf `dropped_events` | — | 0（四次 run 均为 0） |
| `preflight` | — | pass=15 warn=0 fail=0 |
| 采集窗口 | — | `capture` 10.0s，`setup` 2.4–2.7s，`teardown` 1.1s |

四次均 `ebpf profile=vllm-ascend`、10 个目标 PID、`blocking attached=4 failed=0`、硬件 8 设备、
metrics 144 points / 72 series；spans 分别为 1,523 / 1,591 / 1,554 / 1,523。未修改
`/etc/vllm-ds4.env`、未重启容器、未注入插件。

> 版本说明：前两次现场 run 的 manifest `tool_version` 显示 `0.6.0-m2`，是本次真机测试发现的
> 历史常量 bug（见 §7 #1）；修复后的 `live3` 与 `final` 正确写为 `0.7.0`。

## 4. 测试矩阵与结果

### T1 超大真实 run（1,063,565 spans / 649 MB）

```bash
cann-ebpf profile --input $EVIDENCE/full1 --view function --format json --out results/c-t1.json
```

| 指标 | 值 |
|---|---|
| ops / measured | 1,063,565 / 1,063,565（100%） |
| wall 总计 | 85,662,326,762 ns |
| 折叠路径 | 17 |
| 耗时 | 49.76 s |
| 峰值 RSS | 23,472 KB（**约 23 MB**） |

**独立交叉校验**：用 Python 逐行求 `sum(duration_ns)` 得 `85662326762`，与 profile 完全相等；
Top 函数也一致（`aclrtCreateStream` 44.77s、`aclrtDestroyStream` 19.23s）。

> 结论：649 MB 输入只用 23 MB RSS，证明「流式折叠、内存与 span 条数无关」在真实数据上成立。

### T2 pprof 互操作（真实数据）

```bash
cann-ebpf profile --input $EVIDENCE/full1 --view function --format pprof --out results/c-t2-big.pb.gz
cann-ebpf profile --input <real-mspti-host> --no-spans --view device --format pprof --out results/c-t2-device.pb.gz
# 拷回 Windows 后用 go tool pprof 读取
go tool pprof -top c-t2-big.pb.gz
```

真实 host run（`cann_wall_ns`）：

```text
      flat  flat%   sum%        cum   cum%
    44.77s 52.27% 52.27%     44.77s 52.27%  function:aclrtCreateStream
    19.23s 22.45% 74.72%     19.23s 22.45%  function:aclrtDestroyStream
     7.18s  8.38% 83.09%      7.18s  8.38%  function:aclrtSynchronizeStreamWithTimeout
     6.06s  7.07% 90.17%      6.06s  7.07%  function:aclrtDestroyEvent
```

真实 msPTI device 时间线（`cann_device_ns`，173,303 条记录）：

```text
    17.08s 39.94% 39.94%     17.08s 39.94%  function:hcom_allGather_
     8.51s 19.91% 59.85%      8.51s 19.91%  function:aiv_all_gather_bfloat16_t
     6.27s 14.67% 74.52%      6.27s 14.67%  function:hcom_reduceScatter_
     2.17s  5.07% 79.60%      2.17s  5.07%  function:hcom_alltoallv_
```

pprof 产物 766 B / 18,914 B（gzip），`file` 识别为 gzip，`go tool pprof` 正常渲染 `flat/cum`。

### T3 真实 msPTI 设备时间线（173,303 条 / 62 MB）

```bash
cann-ebpf profile --input $EVIDENCE/mspti-host \
  --no-spans --view device --format json --out results/c-t3.json
```

| kind | 记录数 | 独立 Python 时长和（ns） |
|---|---:|---:|
| KERNEL | 59,251 | 13,829,464,174 |
| MEMCPY | 74,028 | 2,059,145,580 |
| API | 32,699 | 15,537,911,130 |
| HCCL | 7,325 | 11,332,083,800 |
| **合计** | **173,303** | **42,758,604,684** |

profile 输出 `total=42758604684`、`measured=173303`、`paths=1472`，与独立求和**逐字节相等**。

> 边界：该目录 `spans.jsonl` 为 0 字节，因此这是纯 device 视图；profile 未虚构 host/device join。
> 合成 run（T5）验证了 host+device 同时存在时的 `not_applicable` 计数。

### T4 off-CPU「未测量 ≠ 0」

| 场景 | 证据 | ops | measured | unmeasured | total | completeness |
|---|---|---:|---:|---:|---:|---:|
| `--blocking on`（final run） | 1,523 spans，1,496 行含 `offcpu_ns` | 1,523 | 1,496 | 27 | 188,918,329 ns | 98.2% |
| `--blocking off` | `tracefs-2175931-1796199363`（67,928 spans，0 行含 `offcpu_ns`） | 67,928 | 0 | 67,928 | 0 ns | 0.0% |

```text
offcpu ON : measured=1496 unmeasured=27  total=188918329 completeness=98.2%
offcpu OFF: measured=0    unmeasured=67928 total=0       completeness=0.0%
```

`--blocking off` 的 run 不画「off-CPU=0」的图，而是显示 0 条折叠路径 + `unmeasured=67928`；这正是
项目硬约束要求的语义。`--blocking on` 的 27 条未测量来自嵌套 span（设计上不写 blocking 字段），
不是数据丢失。

### T5 host + device 双流（合成 join run）

```text
final7: 11,859 host spans + 148,466 device records

measure=wall   ops=160325  measured=11859   not_applicable=148466  total=552,588,468
measure=device ops=160325  measured=148466  not_applicable=11859   total=8,020,569,546
```

两种 measure 下「不适用」的一侧都被显式计数，没有把 device 记录算进 host wall，反之亦然。

### T6 跨 run

| 用例 | 输入 | 结果 |
|---|---|---|
| 显式 3 个真实 run | `full-600s/attach`、`full-300s/attach`、`full-180s/attach` | 3 runs，781,558 ops，68,234,868,413 ns，45 条折叠路径，按 `run` 维度分开 |
| wrapper 根目录 | `$EVIDENCE/runs` | 选中 7 个直接子目录 run，并告警 `6 个嵌套目录含证据但未被选中` |

真实跨 run 折叠示例（`--view run`）：

```text
run:orinfer-20261127T195542...;category:handle;function:aclrtCreateStream  18,289,404,722
run:orinfer-20261127T195014...;category:handle;function:aclrtCreateStream  10,349,712,817
run:orinfer-20261127T195542...;category:handle;function:aclrtDestroyStream  7,518,573,549
```

### T7 / T10 跨 run 差分（`profile diff`）

`delta = candidate - baseline`，正数表示候选 run 更贵。

| 用例 | baseline → candidate | baseline | candidate | delta | delta% | 路径 |
|---|---|---:|---:|---:|---:|---:|
| 真实 V4 两窗口（机制验证） | `full-180s/attach` → `fix-120s/attach` | 9,884,380,785 | 10,485,460,844 | +601,080,059 | +6.08% | 15（7 退化/8 改善） |
| 合成 device 两次 | `synthetic-join-final5` → `final6` | 9,152,977,196 | 5,896,300,238 | −3,256,676,958 | −35.58% | 37（21/14） |
| 现场连续采集 | `live3` → `final` | 15,773,517,627 | 16,994,492,332 | +1,220,974,705 | +7.74% | 4（2/2） |

真实 diff 的 Top 项（第一个用例）：

```text
category:handle;function:aclrtCreateStream                  base 4,943,005,514  cand 5,585,288,461  +642,282,947
category:sync;function:aclrtSynchronizeStreamWithTimeout    base   618,415,478  cand   833,120,202  +214,704,724
category:event;function:aclrtQueryEventStatus               base   201,712,784  cand     5,778,011  -195,934,773
```

> 注意：前两个用例的两侧**不是同一固定 workload**（采集窗口/负载不同），只能证明差分机制正确，
> 不能当作性能回归结论。同服务连续采集的第三组同样受在线流量影响，仅用于验证负/正 delta 路径。

### T8 截断证据必须显式失败

```text
head -n 1000 <real spans.jsonl> + 半行 JSON
cann-ebpf profile --input /tmp/trunc-run --format json --out results/t8-trunc.json
exit=4
profile: error: evidence read incomplete: .../spans.jsonl: line 1001: unexpected end of JSON input
partial ops 1000 measured 1000 total 241237758
```

退出码 4、stderr 明确报错、同时保留可读的 1,000 条部分结果（产物存在但不完整）。

## 5. 与既有能力的对照

| 命令 | 输入 | 真实环境结果 |
|---|---|---|
| `validate --config profiles/vllm-ascend.yaml` | profile | OK |
| `preflight` | 环境 | pass=15 warn=0 fail=0 |
| `attach --pid auto --duration 10s --blocking on` | 生产 vLLM | 4 次成功，1,523/1,591/1,554/1,523 spans，dropped=0，health/service/残留正常 |
| `profile`（wall/offcpu/device/跨 run） | 真实证据 | 见 T1–T7 |
| `profile diff` | 真实/合成证据 | 见 T7/T10 |
| `profile --format pprof` | 真实证据 | `go tool pprof` 直接可读 |

## 6. 可复现命令

```bash
BIN=$DELIVERY/bin/cann-ebpf
R=$DELIVERY/results

# T1 超大 run
/usr/bin/time -v $BIN profile --input $EVIDENCE/full1 --view function --format json --out $R/c-t1.json

# T3 真实 device
$BIN profile --input $EVIDENCE/mspti-host \
  --no-spans --view device --format json --out $R/c-t3.json

# T4 offcpu 对照
$BIN profile --input $DELIVERY/runs/final-20261208T013301Z \
  --measure offcpu --stack category,function --format json --out $R/c-t4-on.json
$BIN profile --input $EVIDENCE/runs/tracefs-2175931-1796199363 \
  --measure offcpu --stack category,function --format json --out $R/c-t4-off.json

# T6 跨 run
$BIN profile --input $EVIDENCE/runs/full-600s-20261127T1955Z/attach \
  --input $EVIDENCE/runs/full-300s-20261127T1950Z/attach \
  --input $EVIDENCE/runs/full-180s-20261127T1946Z/attach \
  --view run --format json --out $R/c-t6b.json

# T7/T10 差分
$BIN profile diff --a <baseline> --b <candidate> --view function --format json --out $R/c-t7a.json

# T2 pprof
$BIN profile --input $EVIDENCE/full1 --view function --format pprof --out $R/c-t2-big.pb.gz
go tool pprof -top $R/c-t2-big.pb.gz
```

## 7. 本次真机测试发现并修复的问题

| # | 问题 | 影响 | 修复 |
|---|---|---|---|
| 1 | `attach` 写 manifest 的 `tool_version` 恒为 `0.6.0-m2`（`probes.DefaultToolVersion` 陈旧，CLI 未传入） | 证据链版本不可追溯，与 `cann-ebpf version` 报的 0.7.0 自相矛盾 | `attach` 显式传 `toolVersion`；`DefaultToolVersion` 同步为 `0.7.0`。`live3`/`final` 实测 manifest=`0.7.0` |
| 2 | 跨 run 传 wrapper 根目录（`runs/<name>/attach/` 布局）时，嵌套 run 被静默忽略，只得到偏薄的 profile | 用户以为覆盖了全部 run，实际漏采 | 发现阶段检测「子目录无证据但其子目录有证据」，输出告警；若**只有**嵌套证据则报错并提示显式路径。真机 `$EVIDENCE/runs` 触发告警 6 个 |
| 3 | 交付二进制首次部署时与当前源码重建哈希不一致（构建后又跑了 gofmt） | 交付不可复现 | 以格式化后的源码重建两次确认哈希一致，重新部署并补齐一次现场采集（`final` run）作为最终证据 |

评审阶段已修的问题（`--no-spans --no-device` 零值反转、坏 JSONL 静默 exit 0、wall 缺失当 0、
缺 `dev_id` 归到 davinci0 等）见 `docs/ARCHITECTURE-OPTIMIZATION.md` §5。

## 8. 限制（不得越界解读）

- **不是逐 request**：`batch` 维度仍是 batch 窗口，不能拆成单请求延迟。
- **不是 AI Core 算子级**：device `KERNEL` 名来自 msPTI，未注入 collector 的 run 没有该类记录；
  T3 的 device 数据来自历史 Orinfer 注入窗口，不代表当前 vLLM 的 device 时间线。
- **diff 不代表性能回归**：没有固定 workload 的两次 run 之间只能验证机制；
  只有在「同 workload、同时长、同并发」下才有回归结论（当前环境不具备，见 `docs/B3-*.md`）。
- **超大 run 尚未并行化**：T1 的 49.76 s 主要花在 JSON 解码，属可接受的一次性离线成本。
- **没有 host+device join**：profile 只按现有证据投影，不做 join 推断；T5 用合成 run 仅验证计数语义。

## 9. 结论

在真实 8×910B2 生产环境上，`profile` 与 `profile diff` 的全部设计口径均被验证：

1. 数值可核对：1.06M span 与 173k device 记录的总量与独立求和**完全相等**；
2. 内存有界：649 MB 输入峰值 RSS 23 MB；
3. 缺失不补零：`--blocking off` 的 67,928 条 span 全部计为 `unmeasured`，总时间为 0、无折叠路径；
4. 输出标准：pprof 可被 `go tool pprof` 直接读取，`flat/cum` 与预期一致；
5. 差分可用：正/负 delta、只在单侧出现的路径、Top 排序在真实数据上均正确；
6. 生产安全：四次现场 attach 均 health 200→200、service active、uprobe 残留 0、dropped 0；
7. 交付可复现：二进制两次构建哈希一致，部署副本与源码构建哈希一致，manifest 版本正确。

因此本切片（P0 + P1-3）达到「可交付、可复现、证据可核对」标准。P1-1（`report` 复用读模型）与
P1-2（六视图归位）仍未开始，属于下一阶段工作。
