#!/usr/bin/env bash
# bench-baseline.sh —— 一次采集，出一份可比对的基线（CSV 一行 + 报告 + 诊断 JSON）
#
# 为什么要它：换引擎（Orinfer → vllm-ascend）前后要能拿同一把尺子量。
# 手工跑 attach/report 容易忘记口径，或者两次用了不同的 profile / 时长。
#
# 用法：
#   scripts/bench-baseline.sh --profile orinfer --duration 600s
#   scripts/bench-baseline.sh --profile vllm-ascend --duration 120s --stacks --label v41-smoke
#
# 产物（默认 runs/bench/<label>-<UTC>/）：
#   run/                 spans.jsonl + manifest.json（原始证据）
#   run/stacks/          可选：内核栈折叠文件
#   report.html          单文件报告
#   diagnose.json        diagnose 的结构化结论（含 verdicts / blocking）
#   summary.csv          追加一行，跨运行可直接比对
#   summary.md           人类可读的一页摘要
#
# 退出码：0 成功；2 参数/环境错误；3 采集后解析失败（原始数据仍保留）。
set -euo pipefail

PROFILE=""
DURATION="600s"
OUT_ROOT="runs/bench"
BIN=""
LABEL=""
WITH_STACKS=0
STACKS_DURATION="30s"
NO_METRICS=0

usage() {
  cat <<'EOF'
用法: bench-baseline.sh [选项]

  --profile NAME      必填：orinfer | vllm-ascend（对应 profiles/<NAME>.yaml）
  --duration DUR      采集时长，默认 600s
  --out DIR           产物根目录，默认 runs/bench
  --label NAME        本次标签，默认 <profile>-<UTC 时间戳>
  --stacks            额外采 30s 内核栈（需要 perf_event 权限）
  --stacks-duration D 内核栈时长，默认 30s
  --no-metrics        关闭硬件/进程指标采集（只抓 host span）
  --bin PATH          cann-ebpf 可执行文件，默认 PATH 里的 cann-ebpf
  -h, --help          显示本帮助
EOF
}

die() { printf 'bench-baseline: %s\n' "$*" >&2; exit 2; }

while [ $# -gt 0 ]; do
  case "$1" in
    --profile) PROFILE="${2:-}"; shift 2 ;;
    --duration) DURATION="${2:-}"; shift 2 ;;
    --out) OUT_ROOT="${2:-}"; shift 2 ;;
    --label) LABEL="${2:-}"; shift 2 ;;
    --stacks) WITH_STACKS=1; shift ;;
    --stacks-duration) STACKS_DURATION="${2:-}"; shift 2 ;;
    --no-metrics) NO_METRICS=1; shift ;;
    --bin) BIN="${2:-}"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) die "未知参数：$1（--help 看用法）" ;;
  esac
done

[ -n "$PROFILE" ] || die "--profile 必填（orinfer 或 vllm-ascend）"

# ---- 前置检查 -------------------------------------------------------------
if [ -z "$BIN" ]; then
  if command -v cann-ebpf >/dev/null 2>&1; then
    BIN="$(command -v cann-ebpf)"
  elif [ -x ./bin/cann-ebpf ]; then
    BIN="./bin/cann-ebpf"
  fi
fi
if [ -z "$BIN" ] || [ ! -x "$BIN" ]; then
  die "找不到 cann-ebpf 可执行文件，用 --bin 指定"
fi

PROFILE_FILE="profiles/${PROFILE}.yaml"
[ -f "$PROFILE_FILE" ] || die "找不到 profile：$PROFILE_FILE"

for t in python3 awk grep; do
  command -v "$t" >/dev/null 2>&1 || die "缺少依赖命令：$t"
done

command -v npu-smi >/dev/null 2>&1 || printf 'bench-baseline: 警告：没有 npu-smi，硬件指标可能为空\n' >&2

STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
LABEL="${LABEL:-${PROFILE}-${STAMP}}"
WORK="${OUT_ROOT}/${LABEL}"

case "$WORK" in
  *..*) die "拒绝使用包含 '..' 的输出路径：$WORK" ;;
esac

mkdir -p "$WORK"
RUN_DIR="${WORK}/run"
CSV="${OUT_ROOT}/summary.csv"

printf '== bench-baseline ==\n'
printf '  profile : %s (%s)\n' "$PROFILE" "$PROFILE_FILE"
printf '  duration: %s\n' "$DURATION"
printf '  workdir : %s\n' "$WORK"
printf '  binary  : %s\n' "$BIN"

# ---- 1. 采集 --------------------------------------------------------------
ATTACH_ARGS=(attach --profile "$PROFILE" --duration "$DURATION" --output "$RUN_DIR")
if [ "$NO_METRICS" -eq 0 ]; then
  ATTACH_ARGS+=(--metrics on --metrics-memory on --metrics-network on)
else
  ATTACH_ARGS+=(--metrics off)
fi

printf '\n[1/4] attach（%s）...\n' "$DURATION"
if ! "$BIN" "${ATTACH_ARGS[@]}"; then
  die "attach 失败：确认目标进程在跑、且与 profile 的匹配条件一致"
fi

[ -f "${RUN_DIR}/spans.jsonl" ] || die "采集没有产出 spans.jsonl：$RUN_DIR"

if [ "$WITH_STACKS" -eq 1 ]; then
  printf '\n[1b/4] stacks（%s）...\n' "$STACKS_DURATION"
  if ! "$BIN" stacks --pid auto --duration "$STACKS_DURATION" --out "${RUN_DIR}/stacks"; then
    printf 'bench-baseline: 警告：stacks 失败（缺 perf_event 权限？），继续\n' >&2
    WITH_STACKS=0
  fi
fi

# ---- 2. 报告 --------------------------------------------------------------
printf '\n[2/4] report ...\n'
REPORT_ARGS=(report --input "$RUN_DIR" --out "${WORK}/report.html")
if [ "$WITH_STACKS" -eq 1 ]; then
  REPORT_ARGS+=(--stacks "${RUN_DIR}/stacks")
fi
if ! "$BIN" "${REPORT_ARGS[@]}"; then
  printf 'bench-baseline: 警告：report 失败，原始数据保留\n' >&2
fi

# ---- 3. 结构化诊断 --------------------------------------------------------
printf '\n[3/4] diagnose --json ...\n'
if ! "$BIN" diagnose --input "$RUN_DIR" --json > "${WORK}/diagnose.json" 2>"${WORK}/diagnose.err"; then
  printf 'bench-baseline: 警告：diagnose 失败，见 %s\n' "${WORK}/diagnose.err" >&2
  : > "${WORK}/diagnose.json"
fi

# ---- 4. 汇总成一行 --------------------------------------------------------
printf '\n[4/4] 汇总 ...\n'
python3 - "$WORK" "$RUN_DIR" "$PROFILE" "$LABEL" "$CSV" "$WITH_STACKS" <<'PY'
import csv, json, os, statistics, sys

work, run_dir, profile, label, csv_path, with_stacks = sys.argv[1:7]
with_stacks = with_stacks == "1"

# ---- spans.jsonl：全局分位与吞吐（诊断 JSON 只给每函数分位） ----
durations, submit, memcpy_ops, memcpy_bytes = [], 0, 0, 0
offcpu_sum = futex_sum = 0
t_min = t_max = None
spans = 0

with open(os.path.join(run_dir, "spans.jsonl"), encoding="utf-8", errors="replace") as fh:
    for line in fh:
        line = line.strip()
        if not line:
            continue
        try:
            s = json.loads(line)
        except json.JSONDecodeError:
            continue
        spans += 1
        d = s.get("duration_ns") or 0
        durations.append(d)
        start = s.get("start_ns") or 0
        end = s.get("end_ns") or (start + d)
        t_min = start if t_min is None else min(t_min, start)
        t_max = end if t_max is None else max(t_max, end)
        offcpu_sum += s.get("offcpu_ns") or 0
        futex_sum += s.get("futex_ns") or 0
        if (s.get("category") or "") == "submit":
            submit += 1
        if s.get("size_bytes"):
            memcpy_ops += 1
            memcpy_bytes += s["size_bytes"]

window_s = ((t_max - t_min) / 1e9) if (t_min is not None and t_max is not None) else 0.0

def pct(vals, p):
    if not vals:
        return 0.0
    vals = sorted(vals)
    k = (len(vals) - 1) * p
    lo, hi = int(k), min(int(k) + 1, len(vals) - 1)
    return (vals[lo] + (vals[hi] - vals[lo]) * (k - lo)) / 1e6  # ns -> ms

# ---- diagnose.json：结论与阻塞占比以它为准 ----
diag = {}
if os.path.getsize(os.path.join(work, "diagnose.json")) > 0:
    with open(os.path.join(work, "diagnose.json"), encoding="utf-8") as fh:
        diag = json.load(fh)

blocking = diag.get("blocking") or {}
verdicts = diag.get("verdicts") or []
verdict_names = ",".join(v.get("verdict", "") for v in verdicts)

# ---- probe_stats.json：探针计数（attach 不产出，老 cann 命令才写） ----
probe_launch_per_s = ""
ps_path = os.path.join(run_dir, "probe_stats.json")
if os.path.exists(ps_path):
    try:
        ps = json.load(open(ps_path, encoding="utf-8"))
        rows = ps if isinstance(ps, list) else ps.get("rows") or []
        entries = sum(int(r.get("entries") or 0) for r in rows)
        if window_s > 0 and entries:
            probe_launch_per_s = round(entries / window_s, 1)
    except Exception:
        pass

row = {
    "label": label,
    "profile": profile,
    "window_s": round(window_s, 3),
    "spans": spans,
    "spans_per_s": round(spans / window_s, 1) if window_s > 0 else "",
    "p50_ms": round(pct(durations, 0.50), 4),
    "p95_ms": round(pct(durations, 0.95), 4),
    "p99_ms": round(pct(durations, 0.99), 4),
    "offcpu_ratio": round(float(blocking.get("offcpu_ratio") or 0), 4),
    "futex_ratio": round(float(blocking.get("futex_ratio") or 0), 4),
    "submit_spans_per_s": round(submit / window_s, 1) if window_s > 0 else "",
    "memcpy_ops": memcpy_ops,
    "memcpy_mb": round(memcpy_bytes / 1e6, 1),
    "probe_entries_per_s": probe_launch_per_s,
    "verdicts": verdict_names,
    "stacks": "yes" if with_stacks else "no",
    "run_dir": run_dir,
}

fields = list(row.keys())
write_header = not os.path.exists(csv_path) or os.path.getsize(csv_path) == 0
os.makedirs(os.path.dirname(csv_path) or ".", exist_ok=True)
with open(csv_path, "a", newline="", encoding="utf-8") as fh:
    w = csv.DictWriter(fh, fieldnames=fields, lineterminator="\n")
    if write_header:
        w.writeheader()
    w.writerow(row)

# ---- 一页摘要 ----
lines = [
    "# 基线：%s" % label,
    "",
    "| 项 | 值 |",
    "|---|---|",
    "| profile | `%s` |" % profile,
    "| 窗口 | %.1f s |" % window_s,
    "| spans | %d（%.1f/s） |" % (spans, (spans / window_s) if window_s else 0),
    "| p50 / p95 / p99 | %.4f / %.4f / %.4f ms |" % (row["p50_ms"], row["p95_ms"], row["p99_ms"]),
    "| off-CPU 占比 | %.1f%% |" % (100 * row["offcpu_ratio"]),
    "| futex 占比 | %.1f%% |" % (100 * row["futex_ratio"]),
    "| submit span 速率 | %s /s（采样值，非调用次数） |" % row["submit_spans_per_s"],
    "| memcpy | %d 次 / %.1f MB |" % (memcpy_ops, row["memcpy_mb"]),
    "| 探针计数速率 | %s |" % (probe_launch_per_s or "无 probe_stats.json"),
    "| 原始证据 | `%s` |" % run_dir,
    "",
    "## 结论（diagnose）",
    "",
]
if verdicts:
    for v in verdicts:
        lines.append("- **%s**（置信度 %.2f）：%s" % (v.get("verdict"), float(v.get("confidence") or 0), v.get("reason", "")))
else:
    lines.append("- 无判定：可能是窗口太短、或阻塞探针未开启（`blocking_available` 见 diagnose.json）")

lines += [
    "",
    "## 怎么和下一次比",
    "",
    "同一个 `--profile` + 同一个 `--duration` 再跑一次，然后比 `summary.csv` 里这几列：",
    "",
    "- `spans_per_s` / `submit_spans_per_s`：换引擎后提交量涨了几倍",
    "- `offcpu_ratio`：host 是在等还是在算",
    "- `verdicts`：`launch_storm` 出现说明提交路径成了瓶颈",
    "",
]
with open(os.path.join(work, "summary.md"), "w", encoding="utf-8") as fh:
    fh.write("\n".join(lines) + "\n")

print("  窗口 %.1fs  spans %d  p95 %.4fms  off-CPU %.1f%%  判定: %s"
      % (window_s, spans, row["p95_ms"], 100 * row["offcpu_ratio"], verdict_names or "无"))
print("  已追加: %s" % csv_path)
PY

printf '\n完成：\n'
printf '  报告   %s\n' "${WORK}/report.html"
printf '  摘要   %s\n' "${WORK}/summary.md"
printf '  诊断   %s\n' "${WORK}/diagnose.json"
printf '  汇总表 %s\n' "$CSV"
