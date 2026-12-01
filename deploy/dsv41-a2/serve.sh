#!/usr/bin/env bash
# 容器入口：把环境变量拼成 vllm serve 参数。
# 所有可调项都在 .env / docker-compose.yml 的 environment 里，改这里只改结构。
set -euo pipefail

MODEL_PATH="${MODEL_PATH:?MODEL_PATH is required}"
PORT="${PORT:-8000}"
SERVED_NAME="${SERVED_NAME:-dsv41}"
DP="${DP:-8}"
TP="${TP:-1}"
QUANT="${QUANT:-ascend}"
MAX_MODEL_LEN="${MAX_MODEL_LEN:-32768}"
MAX_NUM_BATCHED_TOKENS="${MAX_NUM_BATCHED_TOKENS:-4096}"
MAX_NUM_SEQS="${MAX_NUM_SEQS:-8}"
GPU_MEM_UTIL="${GPU_MEM_UTIL:-0.90}"

ENGRAM_JSON=$(printf '{"cpu_offload":%s,"dp_shared_memory":%s}' \
  "${ENGRAM_CPU_OFFLOAD:-true}" "${ENGRAM_DP_SHARED_MEMORY:-true}")
GRAPH_JSON=$(printf '{"cudagraph_mode":"%s"}' "${CUDAGRAPH_MODE:-FULL_DECODE_ONLY}")

args=(
  serve "$MODEL_PATH"
  --host 0.0.0.0 --port "$PORT"
  --served-model-name "$SERVED_NAME"
  --data-parallel-size "$DP" --tensor-parallel-size "$TP" --enable-expert-parallel
  --quantization "$QUANT"
  --tokenizer-mode deepseek_v41
  --reasoning-parser deepseek_v41
  --tool-call-parser deepseek_v41
  --enable-auto-tool-choice
  --trust-remote-code
  --safetensors-load-strategy lazy
  --block-size 128
  --max-model-len "$MAX_MODEL_LEN"
  --max-num-batched-tokens "$MAX_NUM_BATCHED_TOKENS"
  --max-num-seqs "$MAX_NUM_SEQS"
  --gpu-memory-utilization "$GPU_MEM_UTIL"
  --enable-prefix-caching
  --no-swa-bounded-replay
  --engram-config "$ENGRAM_JSON"
  --compilation-config "$GRAPH_JSON"
)

# 阶段 2：DSpark 投机解码（权重里带 draft 头才可开）
if [ "${SPEC:-0}" = "1" ]; then
  args+=(--speculative-config "$(printf '{"method":"dspark","num_speculative_tokens":%s}' "${SPEC_TOKENS:-5}")")
fi

# 阶段 3：异步调度（CPU 调度与 device 重叠）
if [ "${ASYNC_SCHED:-0}" = "1" ]; then
  args+=(--async-scheduling)
fi

# 阶段 4：专家负载均衡（decode 吞吐上不去时再开）
if [ "${EPLB:-0}" = "1" ]; then
  args+=(
    --enable-eplb
    --eplb-config "$(printf '{"window_size":%s,"step_interval":%s,"policy":"stair","num_redundant_experts":%s}' \
      "${EPLB_WINDOW:-1000}" "${EPLB_STEP:-3000}" "${EPLB_REDUNDANT:-16}")"
  )
fi

if [ "${ENFORCE_EAGER:-0}" = "1" ]; then
  args+=(--enforce-eager)
fi

# 把最终命令打印出来，出问题时能直接复现（不含密钥）
echo "[dsv41] model=$MODEL_PATH dp=$DP tp=$TP quant=$QUANT len=$MAX_MODEL_LEN seqs=$MAX_NUM_SEQS"
printf '[dsv41] cmd: vllm'
printf ' %q' "${args[@]}"
printf '\n'

# 同时落一份日志到挂载目录；exec 让 vllm 成为 PID 1，容器的 SIGTERM 能直达
if [ -d /logs ]; then
  exec > >(tee -a /logs/serve.log) 2>&1
fi

exec vllm "${args[@]}"
