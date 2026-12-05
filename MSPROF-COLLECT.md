# 用 msprof 采一次算子级数据（操作手册）

适用：需要**逐算子**的 count / 耗时 / 占比（`ops` 命令的数据来源）。
不适用：只需要每卡 AI Core / HBM 利用率——那用 `sample --msprof`，不停服务。

日期：2026-12-02 ｜ 在 <TARGET_HOST> 上核对过容器、路径与磁盘。

---

## 0. 为什么必须"接管启动"

`msprof` **不能挂到已运行的进程上**：

```text
msprof --dynamic=on --pid=<pid>   →   no valid pid values
```

这是 CANN 9.0.1 / 9.2.0 的行为（见 [OP-LEVEL-VERIFICATION.md](OP-LEVEL-VERIFICATION.md) 第 2 条）。
所以采一次算子级数据 = **停掉应用 → 用 msprof 拉起应用 → 跑一段负载 → 停应用 → 等 msprof 导出**。
这是一次**有损操作**，要维护窗口，不能放在无人值守的日常采集里。

| 想要什么 | 用什么 | 要不要停服 |
|---|---|---|
| 逐算子 count / 耗时 / 占比 | `msprof` 接管启动 → `cann-ebpf ops` | **要** |
| 每卡 AI Core / HBM 利用率 | `cann-ebpf sample --msprof`（system profiling） | 不要 |
| host 调用、驱动、内存、网络等 | `cann-ebpf attach` / `sample` | 不要 |

## 1. 前置检查（2 分钟）

```bash
# 容器在跑吗（本机是 <WORKLOAD_CONTAINER> / v0.30.0rc2）
docker ps --format '{{.Names}}  {{.Image}}  {{.Status}}' | grep -i orinfer

# msprof 在容器里（host 上没有 toolkit，只有容器里有）
docker exec <WORKLOAD_CONTAINER> ls -l /usr/local/Ascend/ascend-toolkit/latest/bin/msprof

# 磁盘：原始数据是数十 GB 级，导出 json 约 1/10
df -h /tmp /data
```

实测环境：`/tmp`（tmpfs）约 1005 GB 可用，`/data` 约 591 GB 可用；一次 180 秒窗口的原始数据约 60 GB，
`mindstudio_profiler_output/msprof_*.json` 4.5 GB。

**时间预算**：采集窗口 + 导出等待（约 5 分钟）+ 解析（`ops` 流式，几分钟）。

## 2. 操作步骤

```bash
C=<WORKLOAD_CONTAINER>                  # 容器名
RUN=/workspace/msprof-run          # 容器内输出目录（建议落在 /data 挂载点）
```

### 2.1 备份启动脚本

```bash
cp -a /data/tools/orinfer-run/start-orinfer.sh \
      /data/tools/orinfer-run/start-orinfer.sh.bak-$(date +%Y%m%d-%H%M%S)
```

### 2.2 停掉现有服务进程（容器保持运行）

```bash
docker exec "$C" bash -lc "pkill -TERM -f 'orinfer serve'"
# 确认退出，最多等 2 分钟
docker exec "$C" bash -lc "for i in \$(seq 1 60); do pgrep -f 'orinfer serve' >/dev/null || exit 0; sleep 2; done; echo still-running"
```

### 2.3 用 msprof 接管启动（前台，别关这个窗口）

```bash
docker exec -it "$C" bash -lc "
  mkdir -p $RUN
  exec msprof --output=$RUN \
    --task-time=l1 --aic-mode=task-based --aic-metrics=PipeUtilization \
    bash /data/tools/orinfer-run/start-orinfer.sh
"
```

三个参数的作用，别省：

| 参数 | 作用 | 省了会怎样 |
|---|---|---|
| `--task-time=l1` | 记录 task 级时间戳 | 拿不到逐算子时间 |
| `--aic-mode=task-based` | 按 task 维度采 | 只有采样点，没有逐算子 |
| `--aic-metrics=PipeUtilization` | 采算力管道利用率 | 没有 pipe ratio |

### 2.4 跑负载

另开窗口发压，或等线上流量。**记下窗口起止时间**——后面算每秒/每 token 要用。

### 2.5 停应用，等 msprof 导出

```bash
docker exec "$C" bash -lc "pkill -TERM -f 'orinfer serve'"
# msprof 收到应用退出后开始导出，约 5 分钟，别中断
```

### 2.6 找到产物

```bash
docker exec "$C" bash -lc "ls -lh $RUN/*/mindstudio_profiler_output/msprof_*.json"
```

## 3. 出报告（`ops`）

`ops` 是**离线解析器**，吃上面那个 `msprof_*.json`。

```bash
# HTML（单文件，内联 SVG）
cann-ebpf ops --dur-unit us --top 20 --html runs/ops/ops.html <msprof_*.json>

# JSON（接自动化）
cann-ebpf ops --dur-unit us --json <msprof_*.json> > runs/ops/ops.json

# 知道窗口内生成 token 数，加上就能算每 token 列
cann-ebpf ops --dur-unit us --tokens 12967 --top 20 --html runs/ops/ops.html <msprof_*.json>
```

要点：

- `--dur-unit us`：msprof 的 `dur` 是微秒。默认是 `ns`，不写会小 1000 倍。
- trace 里混着 `ph:"M"` 元数据与 `ph:"C"` 计数器，**会被跳过并计数**：
  `trace: 1 file(s), events: 129365, window: 0.214s, skipped: 32312 metadata/counter records`。
- 原始 trace 4.5 GB 也没问题，`ops` 是流式解析，不整个读进内存。

也可以把算子级并进主报告：

```bash
cann-ebpf report --input runs/full --msprof-trace <msprof_*.json> --msprof-dur-unit us \
  --format html,md --out runs/full/report.html
```

## 4. 恢复服务

```bash
docker restart "$C"
docker exec "$C" bash -lc "pgrep -f 'orinfer serve' && echo ok"
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8000/health
```

## 5. 常见坑

| 现象 | 原因 | 处理 |
|---|---|---|
| `msprof: no valid pid values` | 试图动态挂载 | 只能接管启动，见 §2.3 |
| `ops` 报 `not a Chrome trace event` | 老版本解析器不认 metadata 记录 | 升级到含本修复的版本；现在会跳过并计数 |
| 耗时数值小 1000 倍 | `dur` 单位是 us，忘了 `--dur-unit us` | 补上 |
| 导出等很久 / 磁盘爆 | 原始数据数十 GB | 控制窗口长度，`df -h` 先看余量 |
| `orinfer` 起不来 | 上一轮进程没退干净，端口占用 | `pgrep -f 'orinfer serve'` 确认全部退出再起 |
| 只有采样点没有逐算子 | 少了 `--aic-mode=task-based` | 三个参数都要给 |

## 6. 实测结果（本机，含截图）

### 6.1 解析结果

用 11-29 验证留下的 31 MB 子集 trace 跑 `ops`，命令与结果：

```bash
cann-ebpf ops --dur-unit us --top 12 --html /tmp/ops-real.html \
  /data/docker/.../mpprof2/PROF_.../mindstudio_profiler_output/msprof_20261129152416.json
```

```text
ops: html written to /tmp/ops-real.html
trace: 1 file(s), events: 129365, window: 0.214351s, skipped: 32312 metadata/counter records
  .../msprof_20261129152416.json

NAME                                                COUNT    SUM_DUR(ms)      PER_SEC   SHARE%
Free                                                16139       2135.851     75292.30    29.32
AscendCL@aclrtSynchronizeDeviceWithTimeout          16138       1558.999     75287.63    21.40
Computing                                           16139       1273.360     75292.30    17.48
aclnnMatmul_MatMulCommon_MatMulV2                   16135       1272.521     75273.64    17.47
AscendCL@aclnnInplaceNormalGetWorkspaceSize             2        203.191         9.33     2.79
AscendCL@aclnnMatmul                                16135        198.258     75273.64     2.72
AscendCL@aclnnInplaceNormal                             2        193.352         9.33     2.65
Node@launch                                         16139        128.069     75292.30     1.76
AscendCL@aclnnMatmulGetWorkspaceSize                    1        109.128         4.67     1.50
AscendCL@aclrtLaunchKernelWithHostArgs              16137        101.728     75282.97     1.40
AscendCL@MatMulV2_Tiling                                2         88.742         9.33     1.22
AscendCL@aclrtGetStreamAttribute                    16139          7.812     75292.30     0.11

PID           TID     EVENTS     BUSY(ms)      GAP(ms)     SPAN(ms)    IDLE%
29881799      233          5        0.265        3.455        3.573    92.87
29881599    29230      64562      636.559        0.121      193.315     0.02
29882343        0      16139     1273.360        0.000        3.891     0.00
29882343        3      16139     2135.851        0.000      214.346     0.00
```

读法：

- `events: 129365` 是**任务事件**数；`skipped: 32312` 是被跳过的元数据/计数器记录，
  两者合计才是文件里的记录总数。
- `Free` 与 `Computing` 是 msprof 自己插入的区间标记，不是算子，看占比时要排除它们再看算子。
- `AscendCL@aclrtSynchronizeDeviceWithTimeout` 16,138 次、占 21.40%，与
  [ISSUE-orinfer-call-density.md](ISSUE-orinfer-call-density.md) 里"同步等待主导"的结论一致。
- `Node@launch` 16,139 次对应图模式下的节点下发，和 MatMul 次数同一量级。

![ops 终端输出：129,365 个任务事件，Top 12 算子与线程占用](assets/msprof/ops-terminal.png)

### 6.2 生成的 HTML 报告

同一个 trace 加 `--html` 得到的单文件报告（内联 SVG，离线可看）：

![ops HTML 报告：算子占比、累计耗时、线程 busy/gap](assets/msprof/ops-report.png)

### 6.3 完整采集的已知数据点

| 项 | 值 |
|---|---|
| 窗口 | 180 s（3 并发合成负载） |
| 事件数 | 20,052,923 |
| 原始数据 | ≈ 60 GB |
| 导出 json | ≈ 4.5 GB |
| 墙钟 | 279 s |
| 结论 | 见 [ISSUE-orinfer-call-density.md](ISSUE-orinfer-call-density.md) |

> 6.1 的 31 MB trace 是这次 4.5 GB 采集的**子集**，所以绝对值小得多；两者形状一致（同步等待 +
> MatMul 主导），不要拿子集的数字去对 180 秒窗口的结论。
