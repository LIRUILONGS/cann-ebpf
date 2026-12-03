#!/bin/bash
# Orinfer 单变量 A/B 剧本（**会重启生产服务**）
#
# 只有在明确授权后才可执行。脚本本身带三道闸：
#   1. 必须显式传 --yes
#   2. 必须设置 AB_AUTHORIZED=1
#   3. 执行前打印将要修改的 flag 并要求输入 y 确认
#
# 流程：备份 start-orinfer.sh → 改一个 flag → 重启 → 等就绪 → 采集 90s
#      → 恢复脚本 → 重启 → 校验回到基线
#
# 用法：
#   AB_AUTHORIZED=1 scripts/ab-orinfer.sh --yes \
#       --flag max-speculative-tokens --from 0 --to 8 \
#       --label mtp-cap8
#
# 采集产物：/tmp/ab-<label>-run（attach，含 probe_stats.json）
#           /tmp/ab-<label>-met（Prometheus 采样，含 token 计数）
set -u

# 容器名因环境而异：用环境变量覆盖，不要写死在仓库里
CONTAINER=${CANN_EBPF_CONTAINER:?set CANN_EBPF_CONTAINER to the workload container name}
START=/workspace/run/start-orinfer.sh
BACKUP=/workspace/run/start-orinfer.sh.ab-bak
WAIT=/usr/local/bin/docker

FLAG=""; FROM=""; TO=""; LABEL=""; YES=0
while [ $# -gt 0 ]; do
  case "$1" in
    --flag) FLAG="$2"; shift 2;;
    --from) FROM="$2"; shift 2;;
    --to)   TO="$2";   shift 2;;
    --label) LABEL="$2"; shift 2;;
    --yes) YES=1; shift;;
    *) echo "unknown arg: $1" >&2; exit 2;;
  esac
done

if [ "$YES" != "1" ] || [ "${AB_AUTHORIZED:-0}" != "1" ]; then
  echo "拒绝执行：该脚本会重启生产推理服务。" >&2
  echo "需要同时满足：--yes 且 AB_AUTHORIZED=1（表示已获得明确授权）。" >&2
  exit 3
fi
if [ -z "$FLAG" ] || [ -z "$LABEL" ]; then
  echo "必须提供 --flag 与 --label" >&2; exit 2
fi

say() { echo "[ab $(date +%H:%M:%S)] $*"; }

say "将把 --$FLAG 从 '$FROM' 改为 '$TO'（标签 $LABEL）"
printf "确认执行？输入 y 继续："
read -r ans
[ "$ans" = "y" ] || { say "已取消"; exit 0; }

# 1) 备份
$WAIT exec "$CONTAINER" sh -c "cp -n $START $BACKUP" || { say "备份失败，中止"; exit 4; }
say "已备份到 $BACKUP"

# 2) 改一个 flag（只替换精确的 "--flag value" 片段）
$WAIT exec "$CONTAINER" sh -c \
  "sed -i 's/--$FLAG $FROM/--$FLAG $TO/' $START"
$WAIT exec "$CONTAINER" sh -c "grep -n -- '--$FLAG' $START" || true

# 3) 重启
say "重启服务"
systemctl restart orinfer-v41.service || { say "重启失败，请人工检查"; exit 5; }

# 4) 等就绪
for i in $(seq 1 60); do
  if curl -sf --max-time 2 http://127.0.0.1:8000/health >/dev/null 2>&1 \
     || curl -sf --max-time 2 http://127.0.0.1:8000/metrics >/dev/null 2>&1; then
    say "服务就绪（${i}0s 内）"; break
  fi
  sleep 10
done

# 5) 采集 90 秒
BIN=/tmp/cann-ebpf-ab
RUN=/tmp/ab-$LABEL-run
MET=/tmp/ab-$LABEL-met
mkdir -p "$RUN" "$MET"
P=$(ps -eo pid,stat,rss,comm | awk '$4=="orinfer" && $2 !~ /Z/ && $3>0 {print $1; exit}')
[ -n "$P" ] || { say "找不到 orinfer 进程"; exit 6; }
say "采集 90s（pid=$P）"
"$BIN" sample --prometheus "orinfer=http://127.0.0.1:8000/metrics" \
  --interval 5s --duration 95s --out "$MET" >/dev/null 2>&1 &
"$BIN" attach --pid "$P" --profiles-dir /tmp/profiles --profile orinfer \
  --blocking off --duration 90s --output "$RUN" >/dev/null 2>&1
wait
say "采集完成：$RUN / $MET"

# 6) 恢复并重启
say "恢复原始配置"
$WAIT exec "$CONTAINER" sh -c "cp $BACKUP $START"
systemctl restart orinfer-v41.service
for i in $(seq 1 60); do
  if curl -sf --max-time 2 http://127.0.0.1:8000/metrics >/dev/null 2>&1; then
    say "已恢复到基线配置并启动"; break
  fi
  sleep 10
done

# 7) 对照
if [ -d /tmp/ab-baseline-run ]; then
  "$BIN" compare --baseline /tmp/ab-baseline-run --candidate "$RUN" \
    --baseline-metrics /tmp/ab-baseline-met --candidate-metrics "$MET"
else
  say "提示：先跑一次基线并把产物放到 /tmp/ab-baseline-{run,met} 才能自动对比"
fi
