#!/usr/bin/env python3
import json

import re
import subprocess
import sys

# Two ways to get the flag tables:
#   python3 scripts/gen-commands.py --bin ./cann-ebpf     # runs <cmd> -h
#   python3 scripts/gen-commands.py .analysis/flags.json  # pre-parsed dump
if len(sys.argv) >= 3 and sys.argv[1] == "--bin":
    BIN = sys.argv[2]
    names = ["validate", "preflight", "discover", "attach", "attach-tracefs", "trace",
             "diagnose", "metrics", "sample", "analytics", "compare", "stacks",
             "baseline", "report", "chapters", "report-once", "pids", "ops", "version"]
    flags = {}
    for name in names:
        out = subprocess.run([BIN, name, "-h"], capture_output=True, text=True)
        text = out.stdout + out.stderr
        rows = re.findall(r"^\s+-([a-z0-9-]+)(?:\s+(\w+))?\s*\n\s+(.+)$", text, flags=re.M)
        entries = []
        for f, t, d in rows:
            d = d.strip()
            default = ""
            m = re.search(r"\(default ([^)]*)\)$", d)
            if m:
                default = m.group(1)
                d = d[:m.start()].strip()
            entries.append({"name": f, "type": t, "desc": d, "default": default})
        flags[name] = entries
else:
    FLAGS = sys.argv[1] if len(sys.argv) > 1 else ".analysis/flags.json"
    flags = json.load(open(FLAGS, encoding="utf-8"))
flags["validate"] = [
    {"name": "config", "type": "string", "desc": "config or profile path", "default": ""},
    {"name": "json", "type": "", "desc": "json output", "default": ""},
]
flags["compare"] = []

META = {
    "validate": ("校验配置 / profile 文件", "cann-ebpf validate --config profiles/vllm-ascend.yaml", "只读；不碰目标进程"),
    "preflight": ("环境自检：内核、BTF、BPF 权限、依赖、目标进程可达", "cann-ebpf preflight --json", "attach 前先跑，失败给可执行的修复建议"),
    "discover": ("发现目标进程并给出 attach 计划（默认 dry-run）", "cann-ebpf discover --profile vllm-ascend --json", "看清会挂到哪些 PID/so 再动手"),
    "attach": ("采集 host span（uprobe），可选指标、硬件、自动出报告", "cann-ebpf attach --profile vllm-ascend --duration 10m --out runs/ebpf-x", "最常用的采集入口"),
    "attach-tracefs": ("用 tracefs 方式挂载探针（无 BTF / 兼容路径）", "cann-ebpf attach-tracefs --duration 30s --json", "attach 因 BTF 不可用失败时用"),
    "trace": ("把 spans.jsonl 按 trace 分组打印，用于单请求追踪", "cann-ebpf trace --input runs/x/spans.jsonl --trace-id abc --limit 20", "排查单个请求的调用链"),
    "diagnose": ("对一次 run 做阈值判定，给结论 + 证据", "cann-ebpf diagnose --input runs/ebpf-x --json", "报告顶部的「判定与证据」就是它"),
    "metrics": ("把 metrics.jsonl 导成 Prometheus 文本，或起一个 /metrics 端口", "cann-ebpf metrics --input runs/x --listen 127.0.0.1:9101", "接 Prometheus / Grafana"),
    "sample": ("只采指标、不在目标进程插 uprobe；但 --driver/--memory/--network 仍加载内核 eBPF，需要 root", "cann-ebpf sample --out runs/met --npu-smi --npu-smi-ext --system --interval 5s", "看设备与主机指标"),
    "compare": ("A/B 两次 run 对比（按速率，不按计数）", "cann-ebpf compare --baseline runs/a --candidate runs/b --json", "改配置/改版本前后对比"),
    "analytics": ("对 metrics 做聚合分析，可 csv/json、可按维度分组", "cann-ebpf analytics --input runs/x --group-by lane,handler --format csv", "自己算 P95/分维度账"),
    "stacks": ("按频率采目标进程的内核栈，产出火焰图数据", "cann-ebpf stacks --pid auto --duration 30s --freq 99 --out runs/stacks-x", "看 CPU 卡在内核哪条路径"),
    "baseline": ("扫机器静态清单，出 JSON/MD/HTML（含整机拓扑）", "cann-ebpf baseline --format json,md,html --out baseline --dmi", "换机、扩容、报障时先跑"),
    "chapters": ("一个命令出每个分类的单独报告 + index.html", "cann-ebpf chapters --input runs/x --metrics runs/x/metrics.jsonl --out runs/x/chapters", "要分册给人看时用"),
    "report": ("由已有 run 生成单文件 HTML / Markdown，可按类别导出", "cann-ebpf report --input runs/x --groups device,driver --format html,md --out r.html", "不重新采集，只重新呈现"),
    "report-once": ("发现 + 采集 + 出报告一条龙", "cann-ebpf report-once --pid auto --duration 10m --out runs/once-x", "新手一条命令出结果"),
    "pids": ("按 profile 找目标 PID", "cann-ebpf pids --profile vllm-ascend --json", "给 attach 的 --pid 用"),
    "ops": ("解析 msprof op-level trace，出算子级报告（采集见 docs/MSPROF-COLLECT.md）", "cann-ebpf ops --dur-unit us --tokens 128 --html ops.html msprof_*.json", "算子级定位，需已有 trace"),
    "version": ("打印版本", "cann-ebpf version", "提 issue 时附上"),
}

# Five buckets, ordered by where they sit in the workflow: check the box, take
# the data, produce the deliverable, then dig in; the machine inventory stands
# apart because it is not about a run at all.
CATEGORIES = [
    ("一、机器与版本", "先确认机器是什么、工具是什么版本", [
        "baseline", "version",
    ]),
    ("二、检查与发现", "动手之前先确认环境和目标", [
        "preflight", "validate", "discover", "pids",
    ]),
    ("三、采集", "产生 spans / metrics / stacks 契约文件（具体观测项见上面的能力矩阵）", [
        "attach", "attach-tracefs", "sample", "stacks",
    ]),
    ("四、一条龙", "发现 + 采集 + 出报告", [
        "report-once",
    ]),
    ("五、分析与呈现", "只读已有数据，不重新采集", [
        "diagnose", "report", "chapters", "ops", "trace", "analytics", "compare", "metrics",
    ]),
]
ORDER = [c for _, _, names in CATEGORIES for c in names]

lines = []
lines.append("# 命令参考\n")
lines.append("本文件由 `scripts/gen-commands.py` 从二进制自身的 `-h` 输出生成，参数以代码为准。")
lines.append("重新生成：先导出每个子命令的 help 到 `.analysis/flags.json`，再 `python3 scripts/gen-commands.py`。日期：2026-12-02。\n")
lines.append("通用约定：\n")
lines.append("- 所有命令都支持 `-h` 查看参数；`--json` 为机器可读输出（若该命令有）。")
lines.append("- 采集类命令写到 `--out` 指定的目录，目录里是 `spans.jsonl` / `metrics.jsonl` / `manifest.json` 等契约文件。")
lines.append("- `report` 是只读的：它只读契约文件，不会重新挂探针。\n")

lines.append("验证：2026-12-02 在 <TARGET_HOST>（8×910B2 / openEuler aarch64）上逐个执行过。")
lines.append("17 个用真实数据跑通；`ops` 用 msprof 格式的合成 trace 验证（该机未装 CANN toolkit，无真实 trace）。\n")
lines.append("## 总览\n")
lines.append("按工作流分五组：确认机器 → 查环境 → 采数据 → 一条龙 → 深入分析。\n")
for title, blurb, names in CATEGORIES:
    lines.append("**%s** — %s\n" % (title, blurb))
    lines.append("| 命令 | 用途 | 何时用 |")
    lines.append("|---|---|---|")
    for c in names:
        purpose, example, when = META[c]
        lines.append("| [`%s`](#%s) | %s | %s |" % (c, c, purpose, when))
    lines.append("")

lines.append("## 采集方式与权限\n")
lines.append("三种采集面，权限和侵入性完全不同。把 \"sample 不挂探针\" 理解成 \"什么也不挂\" 是错的：")
lines.append("`sample` 只是不在目标进程里插 uprobe，它的 eBPF 源照样加载内核程序。\n")
lines.append("| 采集面 | 谁在用 | 挂在哪 | 侵入性 | 权限 |")
lines.append("|---|---|---|---|---|")
lines.append("| 用户态 uprobe | `attach`（默认） | 目标进程的 CANN/ACL/HCCL 函数 | 改目标进程代码段（只读插桩） | root / CAP_SYS_ADMIN |")
lines.append("| 内核 eBPF | `attach --metrics-*`、`sample --driver/--memory/--network` | kprobe + tracepoint（ioctl、HDC、DMA/IOVA、memcpy、tcp） | 不进目标进程，挂内核 | root / CAP_BPF |")
lines.append("| 外部工具 / 文件 | `npu-smi`、DCMI、`msprof`、procfs/sysfs、Prometheus | 独立进程或文件系统 | 不碰目标进程 | root（npu-smi、msprof）或普通读权限 |")
lines.append("")
lines.append("因此：`sample --driver --pid <pid>` 的权限要求与 `attach --metrics-driver` **完全一样**，")
lines.append("区别只是 `sample` 不产出 `spans.jsonl`。\n")
lines.append("`--msprof` 属于第三类：它拉起外部 `msprof` 进程做 system profiling，")
lines.append("所以 \"host 上没有 msprof\" 与 eBPF 权限无关——toolkit 通常装在容器里，需要 `--msprof-container`。\n")

lines.append("## 采集能力矩阵\n")
lines.append("命令少是因为**观测项是参数，不是命令**：`attach` 顺带采指标，`sample` 只采指标。")
lines.append("下表是全部观测项与对应开关（间隔下限来自代码，低于下限会被拒绝或降级）。\n")
lines.append("| 观测项 | 采集方式 | `attach` | `sample` | 间隔下限 |")
lines.append("|---|---|---|---|---|")
lines.append("| host span（ACL/HCCL/rts* 调用） | uprobe | 默认开 | — | 事件驱动 |")
lines.append("| 阻塞 off-CPU / futex | tracepoint | `--blocking` | — | 事件驱动 |")
lines.append("| NPU 标量（利用率/频率/HBM/温度/功耗/ECC/电压/PCIe） | npu-smi / DCMI | `--metrics --metrics-npu-backend` | `--npu-smi --dcmi` | 5s |")
lines.append("| DCMI 扩展标量（AIVector/AICPU/CtrlCPU/NPU、clock、HBM 带宽/温度） | dcmi_probe | `--metrics-dcmi-ext` | `--dcmi-ext` | 5s |")
lines.append("| HCCS 被动计数 | `npu-smi -t hccs` | `--metrics-hccs` | `--hccs` | 10s（10s 仅供诊断） |")
lines.append("| 驱动层（ioctl/HDC/门铃/DMA-IOVA） | kprobe + tracepoint | `--metrics-driver` | `--driver` | 事件驱动 |")
lines.append("| 内存 / IOMMU（memcpy 尺寸、IOVA 路径、rcache） | eBPF | `--metrics-memory` | `--memory` | 事件驱动 |")
lines.append("| 网络（tcp send/recv、重传、丢包、dev_queue_xmit） | eBPF | `--metrics-network` | `--network` | 事件驱动 |")
lines.append("| 进程 CPU / RSS | procfs | `--metrics-proc` | `--pid` | 跟随 `--metrics-interval` |")
lines.append("| 主机（CPU/load/mem/PSI/disk/net/thermal/freq） | procfs + sysfs | `--metrics-system` | `--system` | 跟随 `--metrics-interval` |")
lines.append("| cgroup v2 | cgroupfs | `--metrics-cgroup` | `--cgroup` | 跟随基础间隔 |")
lines.append("| Prometheus（Orinfer / vLLM 等） | HTTP 拉取 | `--prometheus --prometheus-include` | `--prometheus --include` | 跟随基础间隔 |")
lines.append("| AI Core 利用率 | msprof system profiling | — | `--msprof --msprof-devices` | 30s |")
lines.append("| 内核栈（火焰图） | perf_event | — | 用 `stacks` 命令 | 99Hz 建议 |")
lines.append("| 算子级 trace（FLOPs/bytes/duration） | msprof trace | `report --msprof-trace` | 用 `ops` 命令 | 离线解析 |")
lines.append("| 机器清单（CPU/内存/PCI/网卡/盘/NPU/HCCS 拓扑） | sysfs + DMI + npu-smi | — | 用 `baseline` 命令 | 一次性 |")
lines.append("")
lines.append("`attach` 侧的指标默认跟随 profile（`--metrics auto`）；要全部打开就显式给全部 `--metrics-*`。")
lines.append("`sample` 至少给一个来源，否则不会产出任何东西。\n")

lines.append("## 已知限制与异常\n")
lines.append("这些都实测过，写在这里避免重复踩：\n")
lines.append("| 场景 | 现象 | 现状 |")
lines.append("|---|---|---|")
lines.append("| 缺 `dcmi_probe` 时请求 `--dcmi-ext` | 以前会**中止整个采集** | 已改：只跳过 DCMI 并 `WARN`，其余源照采 |")
lines.append("| `sample --msprof` 但 host 无 msprof | 采不到利用率，以前仍报 `status=completed` | 已改：`status=degraded` + 提示 `--msprof-container` |")
lines.append("| `report-once --pid auto` | 报 `auto-detection is not supported`，而 `attach` 支持 auto | 设计如此：`report-once` 要先采 span 再采栈，必须给显式 PID |")
lines.append("| `stacks --pid auto` 对 orinfer | auto 只认 vllm 命名，拒绝采样 | 用显式 PID |")
lines.append("| `report` 里没有火焰图 | `attach` 不采内核栈，`report` 要 `--stacks` 才有 | 先跑 `stacks`，再 `report --stacks <dir>` |")
lines.append("| `discover` / `attach-tracefs` 默认 profile | 默认 `vllm-ascend` 会把 orinfer 排除 | 加 `--profile orinfer` |")
lines.append("| `trace` 视图无 trace_id | `traces=0 untraced=N` | 不是 bug：没有 context socket 时天然为空 |")
lines.append("| `compare` 候选 run 缺 manifest window | 报 `run window unknown` | 用两个完整 run 对比 |")
lines.append("| 采样下限 | npu-smi/DCMI-ext 5s、HCCS 10s、msprof 30s，设小了被拒或降级 | 按上限配置 |")
lines.append("")

for title, blurb, names in CATEGORIES:
    lines.append("## %s\n" % title)
    lines.append("%s。\n" % blurb)
    for c in names:
        purpose, example, when = META[c]
        lines.append("### %s\n" % c)
        lines.append("**%s**\n" % purpose)
        lines.append("```bash")
        lines.append(example)
        lines.append("```\n")
        if c == "compare":
            lines.append("```text")
            lines.append("usage: cann-ebpf compare --baseline <run> --candidate <run> \\")
            lines.append("         [--baseline-metrics <dir>] [--candidate-metrics <dir>] [--json]")
            lines.append("```\n")
        fl = flags.get(c, [])
        if fl:
            lines.append("| 参数 | 类型 | 说明 | 默认 |")
            lines.append("|---|---|---|---|")
            for f in fl:
                t = f["type"] or "开关"
                desc = f["desc"].replace("|", "\\|")
                dflt = f["default"].replace("|", "\\|") if f["default"] else "—"
                lines.append("| `-%s` | %s | %s | %s |" % (f["name"], t, desc, dflt))
            lines.append("")
        else:
            lines.append("（无参数）\n")

open("docs/COMMANDS.md", "w", encoding="utf-8", newline="\n").write("\n".join(lines))
print("wrote docs/COMMANDS.md, lines:", len(lines))
