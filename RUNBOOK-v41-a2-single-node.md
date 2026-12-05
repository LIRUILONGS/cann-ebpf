# Runbook：单机 8×910B2 容器化部署 DeepSeek-V4.1-Flash（vLLM Ascend，W4A8）

日期：2026-12-01
状态：**非官方配置**。官方 A2 矩阵里同机部署是 2 节点 DP2/TP8/EP16；本文把它压到单节点 8 卡，形态等价于官方 A2 PD 分离里 **Decode 那一半**（DP8/TP1）。能跑通不等于有性能保证。

部署文件在 [`deploy/dsv41-a2/`](../deploy/dsv41-a2/)，本文只讲决策、边界和排障。

---

## 1. 为什么是 DP8/TP1/EP8，以及为什么用容器

模型是 552B MoE（每 token 激活 8B prefill / 16B decode），384 个路由专家、40 层、KV 压到 890 B/token。

- **权重**：W4A8 约 276–350 GB（专家 4bit、其余多为 8bit）。EP8 把专家切成 1/8，attention 每卡各存一份，净下来大致 **35–45 GB/卡**；
- **KV**：890 B/token ⇒ 128k × 8 并发 ≈ 0.9 GB，**不是瓶颈**；
- **专家**：384 / 8 = 48/卡，整除，不需要 TP；
- **官方佐证**：A2 的 PD 配方里 Decode 侧就是 **DP8/TP1**（8 卡 = 1 个 Decode 节点），单机照抄的就是这一半。

**为什么用容器**：vLLM Ascend 的预编译镜像里已经带了 CANN Toolkit、PyTorch、TorchNPU、vLLM 和 Ascend 算子，宿主机只需要驱动/固件 + Docker + Ascend Docker Runtime。这比在宿主机上对齐 `CANN 9.2.1 + torch 2.10.0 + torch-npu 2.10.0.post7 + Python 3.12` 稳得多，也避免污染现有 Orinfer 环境。

---

## 2. 宿主机前置（三样）

| 依赖 | 版本 | 检查命令 | 不满足的后果 |
|---|---|---|---|
| 驱动 + 固件（HDK） | 与镜像发布说明匹配 | `npu-smi info` 看到 8 张 910B2 | 容器起不来或看不到卡 |
| Docker Engine | ≥ 20.10 | `docker version` | cgroup v2 下 `--device` 传不进容器 |
| Ascend Docker Runtime | ≥ 26.3.0 且为默认 | `docker info --format '{{.DefaultRuntime}}'` → `ascend` | **容器里没有 NPU**，`npu-smi` 报无设备 |

其他：

```bash
free -g          # 主机内存建议 ≥ 1 TB：权重加载 + Engram offload + 512g shm
df -h /data      # 权重 ~300 GB 起
hccn_tool -i 0 -link -g    # 单机靠 HCCS，链路要正常
```

> 宿主机**不需要**装 CANN Toolkit。镜像里带了；宿主机要的是驱动/固件，两者版本必须匹配。

---

## 3. 权重

A2 不能用官方 MXFP checkpoint（那是 950DT 专用）。两条路：

**A. 用转换好的 W4A8（先跑通）**

```bash
pip install -U modelscope
modelscope download --model Eco-Tech/DeepSeek-V4.1-Flash-1017-w4a8 \
  --local_dir /data/weights/DeepSeek-V4.1-Flash-1017-w4a8
ls /data/weights/DeepSeek-V4.1-Flash-1017-w4a8/*.safetensors | wc -l   # 与发布页核对
du -sh /data/weights/DeepSeek-V4.1-Flash-1017-w4a8
```

**B. 用 [ModelSlim](https://github.com/Ascend/msmodelslim) 自己从官方权重转 W8A8**（W4A8 起不来时的退路，精度更稳、显存更紧）

> ModelSlim 转换是重量级操作，建议在单独容器里做，别混在运行容器里。

---

## 4. 启动（容器）

```bash
cd deploy/dsv41-a2
cp .env.example .env
vi .env                    # 只改 MODEL_ROOT（和 MODEL_DIR）

docker compose up -d
docker compose logs -f vllm
```

`docker-compose.yml` 里已经定死的关键项：

| 项 | 值 | 为什么 |
|---|---|---|
| `runtime: ascend` | Ascend Docker Runtime | 不写这行容器里就没有 NPU |
| `network_mode: host` | 8000 直接暴露 | HCCL 走宿主机网卡，少一层 NAT |
| `ipc: host` + `shm_size: 512g` | 主机 IPC/共享内存 | Engram `dp_shared_memory` 与权重加载都要 |
| `ASCEND_VISIBLE_DEVICES=0-7` | 8 卡 | runtime 按它绑定设备 |
| `start_period: 60m` | 健康检查宽限 | 首启 30–90 分钟，这期间不算失败 |
| `VLLM_ENGINE_READY_TIMEOUT_S=36000` | 10 小时 | 别让引擎在加载权重时被判超时 |

`serve.sh` 负责把 `.env` 拼成 `vllm serve`，启动时会打印完整命令（可复现），并同时写 `/logs/serve.log`。

成功的判断标准：日志里 8 个 DP rank 都出现 `Application startup complete.`，`docker compose ps` 变 `healthy`，然后 `bash smoke.sh` 能过。

---

## 5. 分阶段加特性（一次一档）

改 `.env` → `docker compose up -d` → `smoke.sh` → 记四个数（TTFT p95 / tokens/s / 每卡 tokens/s / 显存余量）。

| 阶段 | `.env` | 加什么 | 回退 |
|---|---|---|---|
| 1 | 默认全 0 | DP8/TP1/EP8 + W4A8 + FULL_DECODE_ONLY 图 | — |
| 2 | `SPEC=1` | DSpark 投机解码（权重带 draft 头才可开） | `SPEC=0` |
| 3 | `ASYNC_SCHED=1` | 异步调度，CPU 与 device 重叠（A2 未验证） | `ASYNC_SCHED=0` |
| 4 | `EPLB=1` | 专家负载均衡（decode 吞吐上不去时） | `EPLB=0` |
| 5 | `MAX_MODEL_LEN=131072` → `262144` | 长上下文（KV 便宜，探激活/workspace） | 回上一档 |

调参优先级：`MAX_NUM_SEQS` → `MAX_NUM_BATCHED_TOKENS` → EPLB → SPEC。

---

## 6. 压测

```bash
vllm bench serve --model dsv41 --base-url http://127.0.0.1:8000 \
  --dataset-name random --random-input-len 2048 --random-output-len 256 \
  --num-prompts 64 --request-rate 2
```

参考量级（不是承诺）：8 卡 W4A8 单机 decode 大概率在**几百 tokens/s/卡**。官方 64 卡 decode 集群单卡 13–18k tokens/s/rank，那是 EP64 + DSpark 满配；差一个数量级是正常的。

---

## 7. 排障

| 现象 | 原因 | 处理 |
|---|---|---|
| `unknown runtime: ascend` / 启动即退 | 宿主机没装 Ascend Docker Runtime | 装 MindCluster 里的 Ascend-docker-runtime，`systemctl restart docker` |
| 容器里 `npu-smi` 无设备 | runtime 未生效；Docker < 20.10 | 查 `DefaultRuntime=ascend`；升级 Docker |
| 健康检查长期 `starting` | 首启慢 | 正常，`docker compose logs -f` 看进度 |
| `Insufficient_Host_Memory` / `207001` | 主机大页不足 | 释放主机内存；保持 shm 512g；降 `MAX_NUM_SEQS` |
| 某个 DP rank 反复重启 | 显存不足 | `GPU_MEM_UTIL=0.85`、`MAX_NUM_SEQS=4` |
| `dspark` 缺 draft 权重 | 权重包不含投机头 | `SPEC=0` |
| 输出乱码 / 停不下来 | tokenizer/parser 不对 | 确认 `serve.sh` 里三个 `deepseek_v41` 参数 |
| 起来但吞吐极低、单卡打满其余空闲 | EP 退化 | 试 `DP=1 TP=8`（改 `.env` 后 `up -d`） |

**兜底顺序**：`DP8/TP1/EP8` → `DP1/TP8/EP8` → `MAX_MODEL_LEN=8192 + MAX_NUM_SEQS=1` → 换 W8A8 权重。

---

## 8. 观测

`cann-ebpf` 要 BPF 权限，**跑在宿主机**，不进这个 compose。

换引擎前后要用同一把尺子量，所以用现成脚本跑一次基线（采集 → 报告 → 诊断 → 追加一行 CSV）：

```bash
scripts/bench-baseline.sh --profile vllm-ascend --duration 600s --stacks
# 换引擎前先在同一台机器上跑 --profile orinfer，两份 summary.csv 直接对比
```

手工等价命令：

```bash
cann-ebpf attach --profile vllm-ascend --duration 120s --output runs/ \
  --metrics on --metrics-memory on --metrics-network on
cann-ebpf stacks --pid auto --duration 30s --out runs/<run>/stacks
cann-ebpf report --input runs/<run> --stacks runs/<run>/stacks --out dsv41-a2.html
```

重点看三个判定：

- `launch_storm`（≥5000 次/秒）：EP8 + DSpark 的小提交风暴，命中说明 host 提交路径是瓶颈；
- `memcpy_dominated`：300 GB 权重常驻 + 每 step 搬运；
- `host_lock_contention` / `host_blocked_non_futex`：CP/HCCL 同步等待会落在 off-CPU 上。

服务侧：`vllm:num_requests_running`、`vllm:time_to_first_token_seconds`、`vllm:kv_cache_usage_perc`、`vllm:num_preemptions_total`（`curl :8000/metrics`）。

---

## 9. 明确不保证的部分

1. **不是官方支持的配置**：官方 A2 只有 2 节点 DP2/TP8/EP16，单节点 8 卡零验证数据。
2. **性能不承诺**：EP8 的 decode 通信与负载均衡远差于 EP64，官方明说 decode 靠宽 EP。
3. **精度不承诺**：W4A8 是转换权重，与官方 MXFP 不是同一份数值，上线前用 AISBench 跑自己的集合。
4. **长上下文要自己验**：1M 是模型能力，8 卡能否撑住 1M 的激活/workspace 要实测。
5. **PD 分离、KV 池、EPLB 调优**不在本文范围：先把单机 colocated 站稳。
