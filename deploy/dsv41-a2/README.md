# dsv41-a2：单机 8×910B2 容器化部署 DeepSeek-V4.1-Flash

一个 `docker compose up -d` 把 vLLM Ascend（W4A8）跑起来，配置全部走 `.env`，不用进容器敲命令。

```
deploy/dsv41-a2/
├── docker-compose.yml   # 服务定义：runtime=ascend、host 网络、512g shm、健康检查
├── serve.sh             # 入口：把环境变量拼成 vllm serve 参数（分阶段开关在这里）
├── .env.example         # 所有可调项
└── smoke.sh             # 冒烟：/health → /v1/models → 短请求 → 32k 长上下文
```

## 0. 宿主机只需要的三样

容器里已经带了 CANN Toolkit、PyTorch、vLLM Ascend，**宿主机不装 CANN**，但要：

| 依赖 | 版本 | 检查 |
|---|---|---|
| 驱动 + 固件（HDK） | 与镜像发布说明匹配 | `npu-smi info` 能看到 8 张卡 |
| Docker Engine | ≥ 20.10（cgroup v2 需要，否则 `--device` 传不进容器） | `docker version` |
| Ascend Docker Runtime | ≥ 26.3.0，且是默认 runtime | `docker info --format '{{.DefaultRuntime}}'` → `ascend` |

最后一条最关键：**没有 Ascend Docker Runtime，容器里看不到 NPU**，`npu-smi` 会报没有设备。如果输出是 `runc`：

```bash
# 方式一：compose 里已写 runtime: ascend，无需改；但要确认 docker info 的 Runtimes 里有 ascend
docker info | grep -A2 Runtimes

# 方式二：把 ascend 设成默认
sudo vi /etc/docker/daemon.json   # {"default-runtime": "ascend"}
sudo systemctl restart docker
```

版本低于 26.3.0 时，默认挂载清单里缺 `/usr/local/Ascend/driver/version.info` 和 `/etc/ascend_install.info`，要在 compose 里补两个 `-v <path>:<path>`。

主机内存建议 ≥ 1 TB（权重加载 + Engram offload 都要吃）。

> `ipc: host` 时 compose 里的 `shm_size` 其实不生效——容器直接用宿主机的 `/dev/shm`。上机前确认 `df -h /dev/shm` 足够大（一般默认是内存的一半），太小会报共享内存相关错误。

## 1. 权重

A2 不能用官方 MXFP checkpoint（那是 950DT 的）。用转换好的 W4A8：

```bash
pip install -U modelscope
modelscope download --model Eco-Tech/DeepSeek-V4.1-Flash-1017-w4a8 \
  --local_dir /data/weights/DeepSeek-V4.1-Flash-1017-w4a8
```

下完核对分片数，不足就别启动（会白等半小时）：

```bash
ls /data/weights/DeepSeek-V4.1-Flash-1017-w4a8/*.safetensors | wc -l
du -sh /data/weights/DeepSeek-V4.1-Flash-1017-w4a8
```

## 2. 启动

```bash
cd deploy/dsv41-a2
cp .env.example .env
vi .env                     # 只改 MODEL_ROOT（和 MODEL_DIR）

docker compose up -d
docker compose logs -f vllm # 首启 30–90 分钟：加载 ~300GB 权重 + 首次编 kernel
```

成功的判断标准：日志里 8 个 DP rank 都出现 `Application startup complete.`，然后

```bash
docker compose ps           # STATUS 变成 healthy
bash smoke.sh
```

`start_period: 60m` 的意思是这 60 分钟内健康检查失败不算失败，别看到 `starting` 就以为挂了。

## 3. 分阶段加特性

改 `.env` → `docker compose up -d`（会重建容器）→ 跑 `smoke.sh` → 记录一次压测数据。**一次只加一档**。

| 阶段 | `.env` 改动 | 目的 | 失败就回退到 |
|---|---|---|---|
| 1 | 默认（全 0） | 确认能起来、能出 token | — |
| 2 | `SPEC=1` | DSpark 投机解码 | `SPEC=0` |
| 3 | `ASYNC_SCHED=1` | CPU 调度与 device 重叠 | `ASYNC_SCHED=0` |
| 4 | `EPLB=1` | 专家负载均衡，decode 吞吐 | `EPLB=0` |
| 5 | `MAX_MODEL_LEN=131072` → `262144` | KV 很便宜（890 B/token），探长上下文 | 回上一档 |

每轮记录四个数：TTFT p95、输出 tokens/s、每卡 tokens/s、显存余量（`npu-smi info` 或 `watch -n2 npu-smi info`）。对比清楚了再决定要不要留在这一档。

## 4. 常见问题

| 现象 | 原因 | 处理 |
|---|---|---|
| `unknown runtime: ascend` 或启动即退出 | 宿主机没装 Ascend Docker Runtime | 装 MindCluster 里的 Ascend-docker-runtime 并重启 docker |
| 容器里 `npu-smi` 看不到卡 | runtime 没生效、或 Docker < 20.10 (cgroup v2) | 查 `DefaultRuntime=ascend`；升级 Docker |
| 健康检查长期 `starting` | 首启慢（权重加载/编 kernel） | 正常，等；`docker compose logs -f` 看进度 |
| `Insufficient_Host_Memory` / `207001` | 主机大页不足（Engram offload + shm） | 释放主机内存、`--shm-size` 保持 512g、降 `MAX_NUM_SEQS` |
| 某 DP rank 反复重启 | 显存不够 | `GPU_MEM_UTIL=0.85`、`MAX_NUM_SEQS=4` |
| 输出乱码/停不下来 | tokenizer/parser 没对齐 | 确认三个 `deepseek_v41` 参数没被删（在 serve.sh 里） |
| `dspark` 报缺 draft 权重 | 权重包没带投机头 | `.env` 里 `SPEC=0` |

**改结构而不是改命令**：参数都在 `serve.sh` 里拼，调参只动 `.env`；要加新参数就加到 `serve.sh` 的 `args` 里，保持"可复现"。

## 5. 观测：容器外挂

`cann-ebpf` 需要 BPF 权限，**跑在宿主机上**，不放进这个 compose：

```bash
# 抓 2 分钟的 host 侧（profile 默认就是 vllm-ascend）
cann-ebpf attach --profile vllm-ascend --duration 120s --output runs/ \
  --metrics on --metrics-memory on --metrics-network on

# 内核栈（按 profile 自动找 vLLM 进程树）
cann-ebpf stacks --pid auto --duration 30s --out runs/<run>/stacks

# 出报告
cann-ebpf report --input runs/<run> --stacks runs/<run>/stacks --out dsv41-a2.html
```

重点看 `launch_storm`（EP8 + DSpark 的小提交风暴）、`memcpy_dominated`（300GB 权重的搬运）、以及 off-CPU 类判定（CP/HCCL 同步等待）。

## 6. 明确不在保证范围内的

- 官方 A2 矩阵是 **2 节点 DP2/TP8/EP16**；单机 8 卡没有任何官方验证数据，这套 compose 只是把官方 **PD 配方里 Decode 那一半（DP8/TP1）** 搬到单机。
- 性能不承诺：EP8 远差于 EP64，官方明确说 decode 靠宽 EP 才有吞吐。
- 精度不承诺：W4A8 是转换权重，上线前用 AISBench 跑自己的评测集。
- 长上下文要自己验：1M 是模型能力，8 卡能不能撑住激活/workspace 要实测。

## 7. 清理

```bash
docker compose down            # 停容器
docker compose down --rmi local -v   # 连镜像和匿名卷一起清（权重在宿主 MODEL_ROOT，不受影响）
```
