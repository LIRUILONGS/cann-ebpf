#!/usr/bin/env bash
# 冒烟：模型列表 → 短请求 → 长上下文 →（可选）多模态
# 用法：bash smoke.sh [http://127.0.0.1:8000]
set -euo pipefail

BASE="${1:-http://127.0.0.1:8000}"
MODEL="${MODEL:-dsv41}"

say() { printf '\n== %s ==\n' "$1"; }

say "health"
curl -fsS -o /dev/null -w 'HTTP %{http_code}\n' "$BASE/health"

say "models"
curl -fsS "$BASE/v1/models" | python3 -c 'import json,sys; d=json.load(sys.stdin); print([m["id"] for m in d.get("data",[])])'

say "chat (short)"
curl -fsS "$BASE/v1/chat/completions" \
  -H 'Content-Type: application/json' \
  -d "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"用一句话说明 MoE 的专家并行是什么\"}],\"max_tokens\":128}" \
  | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d["choices"][0]["message"]["content"][:200]); print("usage:", d.get("usage"))'

say "chat (long context ~32k chars)"
python3 - "$BASE" "$MODEL" <<'PY'
import json, sys, urllib.request
base, model = sys.argv[1], sys.argv[2]
filler = "这是用于压长上下文的填充段落，第 %d 段。" * 1
text = "\n".join(filler % i for i in range(1200))
body = {
    "model": model,
    "messages": [{"role": "user", "content": text + "\n\n上面一共出现了多少段？只回数字。"}],
    "max_tokens": 32,
}
req = urllib.request.Request(base + "/v1/chat/completions",
                             data=json.dumps(body).encode(),
                             headers={"Content-Type": "application/json"})
resp = json.load(urllib.request.urlopen(req, timeout=1800))
print("answer:", resp["choices"][0]["message"]["content"][:80])
print("usage:", resp.get("usage"))
PY

say "spec decode metrics (SPEC=1 时才看)"
curl -fsS "$BASE/metrics" 2>/dev/null | grep -E 'vllm:(num_requests_running|time_to_first_token_seconds_sum|kv_cache_usage_perc)' | head -5 || echo "(metrics 端点不可用，跳过)"

printf '\n冒烟完成。\n'
