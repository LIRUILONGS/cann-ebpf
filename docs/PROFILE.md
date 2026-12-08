# `profile`：跨 run 语义 profile（只读）

日期：2026-12-08
状态：代码 + 单测 + **真实 8×910B2 环境验证完成**（见 `docs/PROFILE-REAL-RUN.md`）。
参考：AgentSight（边界追踪、materialized view）与 AgentPProf（semantic operation stack、pprof 输出）的
公开论文与仓库，见 `docs/ARCHITECTURE-OPTIMIZATION.md`。

## 1. 一句话

`cann-ebpf profile` 把 **一次或多次 run 的原始证据**（`spans.jsonl`、`device.jsonl`）在**查询期**
投影成一张可折叠的 profile，并输出 **summary / folded / pprof / json**。它是 `diagnose`（单 run 定位）
和 `report`（单 run 仪表盘）之外的第三类只读消费者：**跨 run 聚合**。

```bash
# 单 run：哪些函数占 wall time 最多（inclusive + exclusive）
cann-ebpf profile --input runs/ebpf-20261208T000000Z

# 跨 run：同一 workload 的多次采集按 run 分开
cann-ebpf profile --input runs/ --view run --measure wall

# off-CPU 归因；未采样的 span 会被记为 unmeasured，不会当成 0
cann-ebpf profile --input runs/ebpf-... --measure offcpu --stack thread,function

# 设备侧：按卡/kind 折叠 kernel/memcpy/HCCL 时间
cann-ebpf profile --input runs/ebpf-... --view device --no-spans

# 产物：pprof（go tool pprof 可直接读）、folded（火焰图渲染器）、json
cann-ebpf profile --input runs/ebpf-... --view device --format pprof --out device.pb.gz
go tool pprof -top device.pb.gz

# 跨 run 差分：同一 workload 两次 run 的 signed diff（正数=候选更贵）
cann-ebpf profile diff --a runs/base --b runs/cand --view function --format json --out diff.json
```

## 2. 数据流

```text
runs/*/spans.jsonl     ─┐
runs/*/device.jsonl    ─┴─> Op（统一 operation 读模型）
                              │
                              ├─ Filter（source/kind/category/function/pid/batch/min_value）
                              ├─ View（stack 维度 + 单一 additive measure）
                              └─ fold（相同路径求和）
                                     │
                                     ├─ summary（人读，inclusive + exclusive）
                                     ├─ folded（渲染器读）
                                     ├─ pprof（go tool pprof 读）
                                     ├─ json（机器读）
                                     └─ diff（两个 Result 的有符号差分，见 §7）
```

关键点：

- **证据不可变**：`profile` 只读，不 attach、不采样、不写 run 目录。
- **流式加载**：`runlog.ScanSpans` / `device.ScanSpans` 逐条解码，内存只与**不同折叠路径数**有关，
  不与 span 条数有关；跨 run 不需要先把所有 run 读进内存。
- **查询期决定口径**：同一份证据可以换 stack、换 measure，不需要重新采集。

## 3. 模型

### 3.1 Operation

一个 `Op` 是所有 host span 和 device record 的统一投影，字段全部来自原始证据：

| 字段组 | 来源 | 说明 |
|---|---|---|
| `source` | 证据文件 | `span` / `device` |
| `kind` | span=`span`；device=`API/KERNEL/MEMCPY/HCCL` | 不发明新类别 |
| `name/category/library` | span.function/category/library；device.name | device 的 category 固定 `device` |
| `pid/tid/comm/thread_name/dev_id/stream_id/batch_id/ret/phase` | 原始字段 | 只作维度与状态 |
| `wall_ns` | `duration_ns`，缺失时 `end-start` | 不补造 |
| `offcpu_ns` / `futex_ns` | 原始指针字段 | **nil 表示未测量**，与 0 区分 |
| `device_ns` | device duration | 设备执行时长，**不是** host wall time |

### 3.2 Measure（additive，可加）

| measure | 适用 source | 单位 | 缺省视图 |
|---|---|---|---|
| `wall` | span | ns | function/category/thread/batch/library/run |
| `offcpu` | span | ns | 需 `--blocking on` 采集 |
| `futex` | span | ns | 需 `--blocking on` 采集 |
| `device` | device | ns | `--view device` |
| `count` | 全部 | 操作数 | `--view source` |

**非 additive 的量一律不做 measure**：利用率、busy 百分比、p95、token/字节速率等属于报告层派生，
放进 profile 会破坏“父子可加、总量守恒”的前提。

### 3.3 Stack 维度

`run, source, kind, function, category, library, thread, pid, tid, device, stream, batch, status, phase`

- frame 渲染为 `dimension:value`，不同维度即使值相同也不会碰撞；value 里的 `;` 会被替换成 `,`，
  保证 folded 路径可无歧义拆分。
- `thread` 优先 `thread_name`，其次 `comm`，最后回退 `tid:<n>`（`thread_name` 不保证存在）。
- `status` 由 `ret` 派生：`ok` / `error` / `(no-ret)`。
- `device`：host span 的 `dev_id` 是 `omitempty`，**缺失与 0 在 schema 上不可区分**，所以 host span
  的 `dev_id=0` 显示为 `(unknown-device)` 而不是 `davinci0`；device 记录的 `device_id=0` 是真卡 0。
  `pid/tid` 缺失显示 `(no-pid)`/`(no-tid)`。宁可标“未知”，也不把缺失归到某个具体卡/线程。
- 维度值都来自记录本身，**不包含 prompt、tensor、payload 或业务文本**。

### 3.4 View 预置

| `--view` | stack | measure |
|---|---|---|
| `function`（默认） | category > function | wall |
| `category` | category | wall |
| `thread` | pid > thread > function | wall |
| `batch` | batch > function | wall |
| `library` | library > function | wall |
| `device` | device > kind > function | device |
| `source` | source > kind | count |
| `run` | run > category > function | wall |

`--stack` / `--measure` 可以覆盖预置；覆盖后 `--view` 只用于选默认值。

## 4. 完整性口径（重要）

profile 必须能回答“这张图有多少是实测出来的”。`Result` 里为每个被跳过的操作单独计数：

| 计数器 | 含义 |
|---|---|
| `measured_ops` | 该 measure 已采样并计入 |
| `filtered_ops` | 被 `--category/--function/--kind/--pid/--batch` 过滤掉 |
| `not_applicable_ops` | 该 measure 不适用于该 source（例如对 device 记录求 `offcpu`） |
| `unmeasured_ops` | 适用但**未采样**（例如 `--blocking off` 时 `offcpu_ns` 为 nil） |
| `below_min_ops` | 已测量，但低于 `--min-value`，被排除出合计 |

`completeness = (measured + below_min) / (measured + below_min + unmeasured + not_applicable)`。

`below_min` 计入分子：它**已经被测到**，只是被调用方的阈值裁掉；这样调高 `--min-value`
不会让“证据完整性”看起来变差。

这条规则直接对应项目既有硬约束：**字段缺失 = 未测量，不补 0、不补造**。`offcpu` 视图在
`--blocking off` 的 run 上会显示 `unmeasured>0`，而不是画一张“off-CPU 为 0”的图。
`wall` 同理：`duration_ns`、`start_ns/end_ns` 都缺失的 span 记 `unmeasured`，不会按 0 计入。

## 5. 输出格式

| `--format` | 用途 | 说明 |
|---|---|---|
| `summary`（默认） | 人读 | exclusive（leaf）与 inclusive（folded）两个 TopN，带百分比与完整性 |
| `folded` | 火焰图渲染器 | 每行 `<path> <value>` |
| `pprof` | `go tool pprof` / speedscope | 标准 pprof protobuf；`.gz` 后缀自动 gzip |
| `json` | 机器消费 | `cann.profile.v1`，含 view/counters/warnings |

`--out` 为空时写 stdout；pprof 到 stdout 时是**未压缩** protobuf（`go tool pprof` 会自动嗅探 gzip）。

**确定性**：同一份证据 + 同一个 view 生成的 folded 路径与数值完全确定，可直接用于 CI 比较；
pprof 头部的 `time_nanos` 是生成时刻，所以**字节级**不保证跨次相同（比较请用 folded/json）。

pprof 已验证可被 `go tool pprof -top` 直接读取：

```text
Type: cann_wall_ns
      flat  flat%   sum%        cum   cum%
     430us 97.51% 97.51%      430us 97.51%  function:aclrtSynchronizeStream
      10us  2.27% 99.77%       10us  2.27%  function:aclrtMalloc
         0     0% 99.77%       10us  2.27%  category:memory
         0     0% 99.77%      430us 97.51%  category:sync
```

`flat` 是 exclusive，`cum` 是 inclusive；父 frame 的 `flat` 为 0 是折叠语义，不是数据丢失。

## 6. 输入解析

`--input` 可重复，支持三种形态：

1. **run 目录**：含 `spans.jsonl` 和/或 `device.jsonl`；
2. **runs 根目录**：其下**直接子目录**是 run（不递归，避免误扫 `.analysis` 之类目录）；
3. **证据文件**：`spans.jsonl` 或 `device.jsonl`，取其父目录为 run；其它文件名直接报错（退出码 3）。

同一个 run 目录只会被读一次（按 inode 判重，大小写不同的同一路径也算同一个）；run 按 `run_id`
再按路径排序，输出确定。`--no-spans` / `--no-device` 显式关闭某类证据；两者都关会得到空 profile
（`ops=0`），不报错，因为这是调用方的显式选择。

**wrapper 目录会告警**：本项目的证据常见布局是 `runs/<name>/attach/spans.jsonl`。按「直接子目录」发现
run 时，这类嵌套证据不会被隐式选中，但会输出
`warn: ... N 个嵌套目录含证据但未被选中 ...`；若某个根目录**只有**嵌套证据，则直接报错并给出应显式
传入的路径。这样不会静默返回一张偏薄的图。

## 7. 跨 run 差分（`profile diff`）

`profile diff` 用同一套 view/filter 分别加载 baseline（`--a`）和 candidate（`--b`），对折叠路径做
**有符号差分**：

```bash
cann-ebpf profile diff --a runs/base --b runs/cand --view function
cann-ebpf profile diff --a runs/base --b runs/cand --measure offcpu --stack thread,function
cann-ebpf profile diff --a runs/base --b runs/cand --view device --format json --out diff.json
```

| 语义 | 规定 |
|---|---|
| `delta` | `candidate - baseline`；**正数 = 候选更贵（退化）** |
| `delta_pct` | `delta / baseline * 100`；baseline 为 0 时**省略**（不输出无穷大） |
| 只在单侧出现 | `only_in_baseline` / `only_in_candidate` 标记，不伪造 0 侧百分比 |
| 排序 | 按 `|delta|` 降序，再按路径 |
| 两侧口径 | measure 或 stack 不一致直接报错（退出码 2），不跨口径比较 |
| 同 run 自比较 | 输出告警：delta 恒为 0，不能当回归结论 |
| 输出 | `summary`（默认，退化/改善两段）/ `json`（`cann.profile.diff.v1`） |

**可比性是调用方的责任**：命令无法证明两个 run 是同一 workload。没有固定 workload（同 prompt、同并发、
同时长）时，diff 只能验证机制，不能下性能结论；真实环境验证记录见 `docs/PROFILE-REAL-RUN.md`。

## 8. 退出码

| 码 | 含义 |
|---|---|
| 0 | 成功 |
| 2 | 参数/维度/measure 非法 |
| 3 | 输入不是证据（路径不存在、非证据文件、目录下无证据） |
| 4 | 证据读取不完整（JSONL 截断/坏行）、或产物写入失败 |

证据读取不完整时**仍会写出已读到部分的 profile**，但会在 stderr 打 `profile: error: ...` 并以 4 退出，
避免“看起来完整的图”被当成完整证据。所有证据类警告（缺 manifest、run_id 重复等）都会打到 stderr，
与输出格式无关。

## 9. 边界（不要越界）

- **不是逐 request 归因**：`batch` 维度只是 batch 窗口，不能拆成单 request 延迟。
- **不是设备执行时间**：`wall` 是 host 侧耗时；`device` 只来自 `device.jsonl`，没有证据时为 0 条，
  不是“设备不忙”。
- **不是 AI Core 算子级**：device `KERNEL` 名字来自 msPTI，未注入 collector 的 run 没有这一类。
- **不是因果模型**：profile 只做“资源 → 责任维度”的可加投影，不做跨层因果推断。
- **不替代 `report` / `diagnose`**：profile 面向跨 run 聚合与回归；单 run 时间线、指标图、火焰图仍走
  `report`；单 run 低层定位仍走 `diagnose`。

## 10. 验证

```bash
go test ./internal/profile ./internal/runlog ./internal/device ./cmd/cann-ebpf
```

覆盖点：

- wall 缺失时 `end-start` 回退；完全没有时间字段时记 `unmeasured` 而不是 0；
- inclusive/exclusive 折叠与排序；`;` 在 value 里被转义，不破坏 folded 路径；
- `offcpu_ns` 缺失 → `unmeasured`，`completeness=0.5`；
- `--min-value` 不影响 completeness（`below_min` 计入分子）；
- device measure 对 host op 记 `not_applicable`；
- host span 缺失 `dev_id` 显示 `(unknown-device)`，device 记录的 0 号卡是 `davinci0`；
- filter / min-value 只影响计数，不改原始证据；
- 未知维度/measure/重复维度被拒绝；非证据文件被拒绝；
- 跨 run 不折叠（`run` 维度）；同一目录重复传入只读一次；
- 2000 条同路径 span 只产生 1 条折叠路径（折叠后路径数与 span 数无关）；
- **pprof wire 格式自检**（手写解码器，不依赖 go tool）：string_table[0] 为空、
  `Location.line.function_id` 都能在 `Function.id` 里命中、`Sample.location_id[0]` 是最内层 frame、
  sample 值正确、空 profile 仍合法；
- **gzip 与裸 protobuf 字节一致**（`1f 8b` 魔数 + 解压后完全相等）；
- 截断的 JSONL → 返回部分结果 + 非 nil error；CLI 以 4 退出但仍写出部分产物；
- wrapper 根目录 → 告警「嵌套目录含证据但未被选中」；只有嵌套证据时报错并提示显式路径；
- 差分：正/负方向、只在单侧出现、measure/stack 不匹配报错、自比较告警、text/json 两种输出；
- CLI 退出码 0/2/3/4 与产物落盘、`.gz`/非 `.gz` 输出差异。

**真实环境验证**（8×910B2，1,063,565 span / 173,303 device 记录，四次 10s 生产 attach）：

- 总量与独立 Python 求和**完全相等**（85,662,326,762 ns / 42,758,604,684 ns）；
- 649 MB 输入峰值 RSS **23 MB**，耗时 49.76 s；
- `--blocking off` 的 67,928 条 span 全部 `unmeasured`、`total=0`；
- `go tool pprof -top` 可直接读取真实 run 与真实 msPTI device 时间线；
- 四次 attach 前后 health 200→200、service active、uprobe 残留 0、dropped 0。

完整记录（含命令、数字、安全边界）见 `docs/PROFILE-REAL-RUN.md`。

合成证据（2 host span + 1 device record）实跑结果：

```text
profile view=function measure=wall runs=1 ops=8 measured=4 not_applicable=4 total=441000 paths=3
profile view=device   measure=device runs=1 ops=4 measured=4 total=410000 paths=4
```

`ops=8` 是因为 run 同时含 spans 与 device；`wall` 对 4 条 device 记录记 `not_applicable`，属预期。

## 11. attach 自动产物（`profile.json`）

`cann-ebpf attach` 默认在 run 目录写一份 `profile.json`（`--profile-json auto|off`）：

- 内容：`cann.profile.v1` 的 summary 文档（默认 view=`function`、measure=`wall`，包含 ops/measured/
  unmeasured/not_applicable 等计数器与 `completeness`）；
- 登记：写入后追加到 `manifest.json` 的 `artifacts[]`（`kind=profile_json`，含 bytes 与 SHA-256）；
- 只读：不修改 `spans.jsonl`/`device.jsonl`，也不改变既有 segment 哈希；
- 部分证据：读取中断时仍写出部分 profile，但在 stderr 打 `profile_json_error=`，并把 warning 记入
  artifact 摘要；
- 用途：同一 workload 两次 run 的 `profile.json` 可直接比较 folded 值，作为 CI/回归门禁的输入
  （见 P2-1）。

## 12. 下一步（未实现，按需推进）

1. `report` 的部分视图改为优先消费 `internal/profile` 的折叠结果，避免 report 内重复实现聚合；
2. ✅ 跨 run 差分（`profile diff`，见 §7）——已实现并在真机验证；
3. ✅ 跨 run 对比基线（`profile diff` + attach 自动写 `profile.json` 并登记 manifest artifact，见 §7/§11）
   ——已实现；CI 门禁脚本仍可选做；
4. `device` 维度上加入 `correlation` 归属（需要 host/device join 结果作为证据输入）；
5. 超大 run（>1M span）的并行解码：当前 49.76 s 可接受，但可作为 P2 优化；
6. OTel/OTLP 导出（P2-2）：把 `Result` 映射为 GenAI/自定义 span 属性，暂未实现。

以上都依赖同一前提：**先有 `device.jsonl` 或多次 run**，否则保持不可用，不补造。
