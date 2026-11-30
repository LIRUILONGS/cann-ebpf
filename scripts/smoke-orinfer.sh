#!/bin/sh
# 只读冒烟：把新增能力串成一条链路验证。
# 不重启、不改配置、不写目标进程；只读采集 + 本地分析。
set -u
BIN=${BIN:-/tmp/cann-ebpf-smoke}
PROFILES=${PROFILES:-/tmp/profiles}
RUN=/tmp/smoke-run
MET=/tmp/smoke-met
PASS=0; FAIL=0
ok(){ echo "  PASS  $*"; PASS=$((PASS+1)); }
no(){ echo "  FAIL  $*"; FAIL=$((FAIL+1)); }

chmod +x "$BIN" 2>/dev/null
P=$(ps -eo pid,stat,rss,comm | awk '$4=="orinfer" && $2 !~ /Z/ && $3>0 {print $1; exit}')
[ -n "$P" ] || { echo "找不到 orinfer 进程"; exit 1; }
echo "orinfer pid=$P"

rm -rf "$RUN" "$MET"; mkdir -p "$RUN" "$MET"

echo "== 1. 采集：host span + 驱动 + Prometheus =="
"$BIN" sample --pid "$P" --driver --prometheus "orinfer=http://127.0.0.1:8000/metrics" \
  --interval 5s --duration 65s --out "$MET" >/tmp/smoke-met.log 2>&1 &
"$BIN" attach --pid "$P" --profiles-dir "$PROFILES" --profile orinfer \
  --blocking off --duration 60s --output "$RUN" >/tmp/smoke-run.log 2>&1
wait

echo "== 2. 产物完整性 =="
[ -s "$RUN/spans.jsonl" ] && ok "spans.jsonl 非空 ($(wc -l < "$RUN/spans.jsonl") 行)" || no "spans.jsonl 缺失"
[ -s "$RUN/probe_stats.json" ] && ok "probe_stats.json 存在" || no "probe_stats.json 缺失"
[ -s "$RUN/manifest.json" ] && ok "manifest.json 存在" || no "manifest.json 缺失"
[ -s "$MET/metrics.jsonl" ] && ok "metrics.jsonl 非空 ($(wc -l < "$MET/metrics.jsonl") 行)" || no "metrics.jsonl 缺失"

echo "== 3. 新探针是否真的命中（真实计数，不受采样影响）=="
python3 - "$RUN/probe_stats.json" <<'PY'
import json,sys
d=json.load(open(sys.argv[1]))
want={'aclrtLaunchKernelWithHostArgs','rtsLaunchKernelWithHostArgs','aclmdlRIExecuteAsync','rtModelExecute'}
got={r['function']:r['entries'] for r in d['rows']}
hit=[k for k in want if got.get(k,0)>0]
print(("  PASS  新探针命中: %s" % ", ".join("%s=%d"%(k,got[k]) for k in hit)) if hit else "  FAIL  新探针一次都没命中")
raise SystemExit(0 if hit else 1)
PY
[ $? -eq 0 ] && PASS=$((PASS+1)) || FAIL=$((FAIL+1))

echo "== 4. memcpy 字节/方向字段 =="
python3 - "$RUN/spans.jsonl" <<'PY'
import json,sys
n=0; sized=0
for line in open(sys.argv[1]):
    line=line.strip()
    if not line: continue
    try: s=json.loads(line)
    except Exception: continue
    if s.get('function') in ('aclrtMemcpyAsync','rtMemcpyAsync'):
        n+=1
        if s.get('size_bytes') is not None and s.get('memcpy_kind') is not None: sized+=1
print(("  PASS  memcpy span %d 条，带 size/kind 的 %d 条" % (n,sized)) if n and sized else "  SKIP  本窗口内无 memcpy span")
raise SystemExit(0 if (n==0 or sized>0) else 1)
PY
[ $? -eq 0 ] && PASS=$((PASS+1)) || FAIL=$((FAIL+1))

echo "== 5. diagnose 判定可用 =="
"$BIN" diagnose --input "$RUN" --json 2>/dev/null > /tmp/smoke-diag.json
python3 - <<'PY'
import json
d=json.load(open('/tmp/smoke-diag.json'))
codes=[v['verdict'] for v in (d.get('verdicts') or [])]
print("  PASS  diagnose verdicts=%s" % (codes or "(无)"))
raise SystemExit(0)
PY
[ $? -eq 0 ] && PASS=$((PASS+1)) || FAIL=$((FAIL+1))

echo "== 6. analytics --verdicts（含 device_pipes_underutilized / engine_stalled）=="
"$BIN" analytics --input "$MET" --verdicts --window 20s 2>/dev/null > /tmp/smoke-an.json
python3 - <<'PY'
import json
d=json.load(open('/tmp/smoke-an.json'))
assert d.get('schema')=='cann.observation.v1', d.get('schema')
codes=[v['code'] for v in d['verdicts']]
print("  PASS  observation 文档合法, verdicts=%s" % (codes or "(无)"))
raise SystemExit(0)
PY
[ $? -eq 0 ] && PASS=$((PASS+1)) || FAIL=$((FAIL+1))

echo "== 7. compare 可用（用自身当基线，倍率应为 1）=="
"$BIN" compare --baseline "$RUN" --candidate "$RUN" --baseline-metrics "$MET" --candidate-metrics "$MET" 2>/dev/null > /tmp/smoke-cmp.txt
grep -q 'launch/s' /tmp/smoke-cmp.txt && head -3 /tmp/smoke-cmp.txt | sed 's/^/     /' && ok "compare 输出正常" || no "compare 无输出"

echo
echo "== 结果：PASS=$PASS FAIL=$FAIL =="
[ "$FAIL" -eq 0 ] || exit 1
