#!/bin/sh
# 复核 README 案例里的"零 token 窗口占比"是否成立。
#
# 这个数字与并发强相关（实测并发 30 时 55%，并发 10 时 10%），所以脚本必须
# 同时输出并发水平，否则结论无法解释。
#
# 用法：BIN=/tmp/cann-ebpf scripts/verify-idle-windows.sh [秒数，默认 300]
set -u
BIN=${BIN:-/tmp/cann-ebpf}
DURATION=${1:-300}
OUT=/tmp/idle-verify
rm -rf "$OUT"; mkdir -p "$OUT"; chmod +x "$BIN" 2>/dev/null

"$BIN" sample --prometheus "orinfer=http://127.0.0.1:8000/metrics" \
  --interval 5s --duration "${DURATION}s" --out "$OUT" >/tmp/idle-verify.log 2>&1

python3 - "$OUT/metrics.jsonl" <<'PY'
import json,sys,collections,statistics
rows=collections.defaultdict(list)
for line in open(sys.argv[1]):
    line=line.strip()
    if not line: continue
    try: r=json.loads(line)
    except Exception: continue
    n=r.get('name',''); v=r.get('value')
    if v is None: continue
    if n in ('orinfer_generated_tokens_total','orinfer_prompt_tokens_total',
             'orinfer_requests_running','orinfer_requests_waiting'):
        rows[n].append((r['mono_ns'], v))
if not rows:
    print("没有采到 orinfer 指标"); raise SystemExit(1)
for k in rows: rows[k].sort()
t0=min(v[0][0] for v in rows.values() if v)
W=10e9
def delta(seq):
    out=collections.defaultdict(float)
    for i in range(1,len(seq)):
        out[int((seq[i][0]-t0)//W)] += max(0.0, seq[i][1]-seq[i-1][1])
    return out
def last(seq):
    return {int((ts-t0)//W): v for ts,v in seq}
gen=delta(rows['orinfer_generated_tokens_total']); prm=delta(rows['orinfer_prompt_tokens_total'])
run=last(rows['orinfer_requests_running'])
b= sorted(set(gen)|set(prm)|set(run))
idle=[x for x in b if gen.get(x,0)==0 and prm.get(x,0)==0 and (run.get(x) or 0)>0]
conc=[run[x] for x in b if x in run]
print("窗口数        : %d (每窗 10s)" % len(b))
print("零 token 窗口 : %d (%.0f%%)" % (len(idle), 100*len(idle)/max(1,len(b))))
if conc:
    print("并发 running  : 中位 %.0f, 范围 %.0f–%.0f" % (statistics.median(conc), min(conc), max(conc)))
print("prompt 中位   : %.0f tokens/10s" % statistics.median([prm.get(x,0) for x in b]))
print("generated 中位: %.0f tokens/10s" % statistics.median([gen.get(x,0) for x in b]))
print()
print("解读：占比随并发变化，引用时必须带上并发水平；零 token 窗口本身是真实的")
print("      （running>0 但 prompt 与 generated 同时为 0）。")
PY
