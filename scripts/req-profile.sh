#!/bin/sh
# 只读：统计 Orinfer 请求画像与 prefix cache 命中率。
# 数据来源：容器内 /workspace/run/server-clean.log，不触碰服务进程。
#
# 用法：CANN_EBPF_CONTAINER=<容器名> scripts/req-profile.sh [日志行数，默认 60000]
set -u
CONTAINER=${CANN_EBPF_CONTAINER:?set CANN_EBPF_CONTAINER to the workload container name}
LINES=${1:-60000}

docker exec "$CONTAINER" sh -c "tail -n $LINES /workspace/run/server-clean.log" > /tmp/req-profile.log 2>/dev/null
echo "lines=$(wc -l < /tmp/req-profile.log)"

python3 - <<'PY'
import re, statistics

req=[]; pf=[]
for line in open('/tmp/req-profile.log', errors='replace'):
    m=re.search(r'(\d+) prompt, (\d+) completion, queue ([0-9.]+)s, generation ([0-9.]+)s, first_token ([0-9.]+)s', line)
    if m:
        req.append([float(x) for x in m.groups()])
    p=re.search(r'prefix \{([^}]*)\}', line)
    if p:
        d=dict(re.findall(r'"(\w+)":([0-9.]+)', p.group(1)))
        if d:
            pf.append({k: float(v) for k, v in d.items()})

print("请求=%d  prefix 记录=%d" % (len(req), len(pf)))
if not req:
    raise SystemExit(1)

def q(x, p):
    x=sorted(x); return x[min(len(x)-1, int(len(x)*p))]

p=[r[0] for r in req]; c=[r[1] for r in req]; qq=[r[2] for r in req]
g=[r[3] for r in req]; ft=[r[4] for r in req]
print("\n%-14s %10s %10s %10s %10s" % ("metric","p50","p90","p99","max"))
for name, arr in (("prompt", p), ("completion", c), ("queue_s", qq), ("ttft_s", ft), ("generation_s", g)):
    print("%-14s %10.2f %10.2f %10.2f %10.2f" % (name, statistics.median(arr), q(arr,0.9), q(arr,0.99), max(arr)))

if pf:
    tot_prompt=sum(p); tot_cached=sum(x.get('cached_tokens',0) for x in pf)
    ev=sum(x.get('evictions',0) for x in pf)
    res=[x.get('resident_bytes',0) for x in pf]
    ent=[x.get('entries',0) for x in pf]
    print("\n按 token 的 prefix 命中率 = %.1f%%" % (100*tot_cached/max(1,tot_prompt)))
    print("常驻前缀缓存: 中位 %.1f GB 最大 %.1f GB" % (
        statistics.median([r/1073741824 for r in res]), max(res)/1073741824))
    print("entries: 中位 %.0f 最大 %.0f" % (statistics.median(ent), max(ent)))
    print("淘汰累计 %.0f（每请求 %.2f 次）" % (ev, ev/max(1,len(pf))))
    same=all(abs(x.get('cached_tokens',0)-x.get('matched_tokens',0))<0.5 for x in pf)
    if same:
        print("注意：cached_tokens 与 matched_tokens 逐条相等，当前构建无法区分两者")

    pairs=sorted(zip(p, [x.get('cached_tokens',0) for x in pf]))
    n=len(pairs)
    print("\nprompt 分段 → 命中率")
    for i in range(5):
        seg=pairs[i*n//5:(i+1)*n//5]
        if not seg: continue
        sp=sum(a for a,_ in seg); sc=sum(b for _,b in seg)
        print("  第%d段 prompt 中位 %8.0f → %.1f%%" % (i+1, statistics.median([a for a,_ in seg]), 100*sc/max(1,sp)))
PY
