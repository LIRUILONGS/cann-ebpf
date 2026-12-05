# Runbook：Orinfer 性能验证（**需要授权，会重启服务**）

本文件描述 <TARGET_HOST> 上 `orinfer-v41` 的三种验证方案。**任何一步执行前必须获得用户明确授权**；
脚本 `scripts/ab-orinfer.sh` 带三重护栏，未授权时直接 `exit 3`，不会产生副作用。

背景结论见 README 的「案例：8 卡推理服务"显存满、算力空转"的定位」。
截至目前已用只读手段排除：MTP 空转、KV offload 带宽、硬件错误、batch 过小、
host 提交饱和、驱动批处理失效。**唯一未闭合项是需要设备侧 op 级时间线。**

## 0. 现状与前置检查

| 项 | 值 | 说明 |
|---|---|---|
| 容器 | `<WORKLOAD_CONTAINER>`，Restart=no | 容器本身不自启 |
| 单元 | `orinfer-v41.service` = **failed** | 现行进程是手工起的，`systemctl` 路径**从未验证** |
| 启动脚本 | 容器内 `/workspace/run/start-orinfer.sh` | 所有参数集中在此 |
| 入口 | `docker exec <WORKLOAD_CONTAINER> /workspace/run/start-orinfer.sh` | 由 systemd ExecStart 调用 |
| 日志 | 容器内 `/workspace/run/server-clean.log` | 进程 stdout/stderr 重定向到此 |
| 锁 | `/workspace/run/a2.lock` | 单实例保护 |

执行前逐项确认：

```bash
docker inspect <WORKLOAD_CONTAINER> --format 'Restart={{.HostConfig.RestartPolicy.Name}}'
systemctl is-active orinfer-v41.service            # 预期 failed/inactive
ps -eo pid,stat,etime,comm | awk '$4=="orinfer"&&$2!~/Z/'
docker exec <WORKLOAD_CONTAINER> sh -c 'test -x /workspace/run/start-orinfer.sh && echo ok'
docker exec <WORKLOAD_CONTAINER> sh -c 'cp -n /workspace/run/start-orinfer.sh /workspace/run/start-orinfer.sh.ab-bak'
```

## 1. 方案 A：基线重启（不改任何参数）

**目的**：验证 systemd 路径能把服务正常拉起并恢复到当前行为。这是所有后续实验的前提，
因为该单元当前是 failed，重启路径未经证实。

```bash
# 1) 记录基线（重启前，只读）
BIN=/tmp/cann-ebpf-ab
$BIN sample --prometheus orinfer=http://127.0.0.1:8000/metrics \
  --interval 5s --duration 95s --out /tmp/ab-baseline-met &
P=$(ps -eo pid,stat,rss,comm | awk '$4=="orinfer"&&$2!~/Z/&&$3>0{print $1;exit}')
$BIN attach --pid "$P" --profiles-dir /tmp/profiles --profile orinfer \
  --blocking off --duration 90s --output /tmp/ab-baseline-run
wait

# 2) 重启（授权后）
systemctl restart orinfer-v41.service
for i in $(seq 1 60); do curl -sf --max-time 2 http://127.0.0.1:8000/metrics >/dev/null && break; sleep 10; done

# 3) 重启后立刻复查同一组指标
```

**成功判据**
- `systemctl is-active` = `active`
- `/metrics` 200，`orinfer_requests_running` 恢复到与重启前同量级
- `aclrtLaunchKernelWithHostArgs` 速率与重启前在同一数量级（用 `probe_stats.json`）
- 8 卡 `npu-smi info -t usages` 无异常

**若失败**：立刻按 §4 回滚，并记录 `journalctl -u orinfer-v41.service -n 200`。

## 2. 方案 B：msprof application profiling（op 级时间线）

**目的**：回答"kernel 间隙有多长、卡在哪个算子"。这是主机侧无法给出的信息。

**代价与风险**（须向用户说明后再执行）
- 业务在 msprof 下运行，吞吐会明显下降；
- msprof 首次接管有失败可能（此前记录：CANN 9.0.1 的 `msprof --pid` 直接崩溃，9.2.0 未验证 op 级）；
- 需要改 `start-orinfer.sh`，把 `exec /opt/orinfer/bin/orinfer ...` 包一层 msprof。

**做法**：把启动行改为（示意，实际参数以 `msprof --help` 为准）

```bash
exec msprof --application=/opt/orinfer/bin/orinfer \
  --output=/workspace/run/msprof-out --ai-core=on --aic-mode=task-based \
  --sys-hardware-mem=on --sys-cpu-profiling=on \
  -- /opt/orinfer/bin/orinfer serve /models/... <其余参数不变>
```

**采样窗口**：启动后等就绪，跑 60–120 秒正常流量即可停（不必长跑）。

**产物与解读**
- `msprof-out/` 下的 op 级 summary / timeline
- 重点看：相邻算子的间隔（gap）、每算子耗时、是否存在大量 <50µs 的小算子
- 与已有证据对照：若 gap 占比高，则"算子粒度"结论成立

## 3. 方案 C：单变量配置 A/B（已有脚本）

```bash
AB_AUTHORIZED=1 scripts/ab-orinfer.sh --yes \
  --flag max-speculative-tokens --from 0 --to 8 --label mtp8
```
脚本会：备份 → 改一个 flag → 重启 → 等就绪 → 采集 90s → **恢复并重启** → 与基线对比。

**注意**：配置类假设大多已被数据排除（batch、MTP），此方案优先级低于方案 B。

## 4. 回滚（任何异常立即执行）

```bash
docker exec <WORKLOAD_CONTAINER> sh -c \
  'cp /workspace/run/start-orinfer.sh.ab-bak /workspace/run/start-orinfer.sh'
systemctl restart orinfer-v41.service
for i in $(seq 1 60); do curl -sf --max-time 2 http://127.0.0.1:8000/metrics >/dev/null && break; sleep 10; done
docker exec <WORKLOAD_CONTAINER> sh -c 'grep -n "max-speculative\|graph\|kv-offload" /workspace/run/start-orinfer.sh'
```

若 systemd 路径起不来（方案 A 就失败的情形），保持容器运行并手工启动：

```bash
docker exec -d <WORKLOAD_CONTAINER> /workspace/run/start-orinfer.sh
```

## 5. 每次实验都要留存的产物

| 产物 | 用途 |
|---|---|
| `probe_stats.json` | 真实调用计数（不受采样影响） |
| `spans.jsonl` | 单次耗时分布（采样即可） |
| `metrics.jsonl`（含 prometheus） | token 速率 |
| `npu-smi info -t usages` 快照 | AICore/HBM/带宽 |
| `msprof` 采样（若方案 B） | pipe 占比 / op 时间线 |

分析命令：

```bash
cann-ebpf diagnose  --input /tmp/ab-<label>-run --json          # 含 launch_storm / handle_churn
cann-ebpf analytics --input /tmp/ab-<label>-met --verdicts --window 20s
cann-ebpf compare   --baseline /tmp/ab-baseline-run --candidate /tmp/ab-<label>-run \
                    --baseline-metrics /tmp/ab-baseline-met --candidate-metrics /tmp/ab-<label>-met
```

## 6. 工具自检（只读，随时可跑）

正式实验前后各跑一次，确认采集链路没有退化：

```bash
BIN=/tmp/cann-ebpf PROFILE_DIR=/tmp/profiles scripts/smoke-orinfer.sh
```

七项检查：产物完整性、新发射探针是否命中、memcpy 的 size/kind 字段、
`diagnose` 判定、`analytics --verdicts` 的 observation 文档、`compare` 输出。
全部通过才继续，任何一项 FAIL 都不要开始实验。
