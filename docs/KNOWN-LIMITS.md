# 已知限制与技术债

这份文件记录**代码里真实存在、但不会马上修**的问题，以及它们的成因和验收方式。
写下来的目的：避免下一个人把它们当成"已经支持"，也避免重复踩。

---

## 1. tracepoint 偏移写死，未做 CO-RE

**现状**：`internal/probes/bpf/cann.bpf.c` 里读 tracepoint 参数用的是硬编码偏移，
例如 `prev_pid@24`、`next_pid@56`、futex `op@24`。这些数字来自 **5.10 aarch64** 的
`struct trace_event_raw_sched_switch` / `raw_syscalls_sys_enter` 布局。

**为什么是问题**：6.x 内核的 tracepoint 结构字段、顺序、类型（如 `prev_state` 变成
`unsigned int`、新增字段与 padding）都可能变；偏移错了不会报错，只会读到**错位数据**，
甚至被 verifier 拒绝。当前目标机是 5.10（openEuler 22.03），所以能工作，但**换内核就不可信**。

**怎么验证**（换机器时必须先做）：

```bash
cat /sys/kernel/tracing/events/sched/sched_switch/format
cat /sys/kernel/tracing/events/syscalls/sys_enter_futex/format
bpftool btf dump file /sys/kernel/btf/vmlinux | grep -A20 'struct trace_event_raw_sched_switch'
```

`format` 文件里每个字段的 `offset:N` 就是运行期真实偏移。

**怎么迁移**：两条路，优先级从高到低：

1. **CO-RE**：引入 `vmlinux.h` + `BPF_CORE_READ` / `__builtin_preserve_access_index`，
   把 legacy `struct bpf_map_def` 换成 BTF 风格 `.maps`。这是一次性投入、长期正确。
2. **加载期回填**：启动时解析 tracefs `format` 文件拿到偏移，通过 `.rodata` 或 map 传给 BPF 程序。
   改动小，但仍然要维护解析器。

现状属于"能跑但不该跨内核复用"，任何换内核的验收都必须重跑上面两条命令。

## 2. `ops` 需要真实的 msprof trace，不能热采

**现状**：`ops` 是离线解析器（`ops.ParsePathResult`），输入是 `mindstudio_profiler_output/msprof_*.json`。

**为什么不能热采**：CANN 的 msprof **不支持动态挂载**（`msprof --dynamic=on --pid=` 报
`no valid pid values`），必须由 msprof 接管进程启动。详见
[MSPROF-COLLECT.md](MSPROF-COLLECT.md)。

**影响**：算子级数据只能在有维护窗口时采，不能像 uprobe/eBPF 那样随时挂。
设备级 AI Core 利用率可以热采（`sample --msprof`），但那是 pipe 级别，**没有逐算子**。

## 3. 容量模型的 `t_entry` 区间宽 8.7 倍

**现状**：[CAPACITY-MODEL.md](CAPACITY-MODEL.md) 里每条目平均 token 数 `t_entry` 的估计区间是
**133–1357**（约 8.7×），导致"扩 prefix cache 能提升多少命中率"的结论只能给区间。

**根因**：日志无法区分"条目"是**逻辑前缀段**（含共享）还是**物理 KV 块**：

| 估计路径 | 每条目字节 | `t_entry` |
|---|---:|---:|
| `resident_bytes / entries`（物理常驻，去重后） | 9.33 MB | ≈ 133–155 |
| `logical_bytes / entries`（逻辑前缀，含共享） | 81.41 MB | ≈ 1163–1357 |

两者相差的 8.7× 正好对应 `shared_bytes` 的去重比（logical = resident + shared）。

**怎么收敛**（一次实验即可）：固定流量，只把 `--prefix-cache-mib` 从 8 GiB 逐步调到 16/32 GiB，
观察命中率变化，用 `Δhit = E_day·t·(1−1/k)/P_day` 反解 `t`。
若提升 **< 0.5 pp**，说明未命中以 compulsory（首次出现）为主，**"容量受限"假设被证伪**，扩容无收益。

## 4. 报告模板是单体，没有 JS 测试

**现状**：`internal/report/template.html` 约 1.2 MB（内嵌 ECharts），单一 `__DATA__` 注入，
`render.go` 用 `strings.ReplaceAll` 拼装。**没有 JS 单元测试**，全局作用域共享。

**已经踩过的坑**：新增一个 section 但忘了登记到 `groups.go` 的 `allSectionIDs`
（`s-hccs` 就是这样漏的：分类导出永远隐藏不了它）。现在由
`internal/report/groups_test.go` 的 `TestEveryTemplateSectionIsRegistered` 守住。

**加图表的安全路径**：

1. 在 `internal/report` 增加 builder，把数据放进 `Data`（新字段风险低，改结构风险高）。
2. 模板 JS 只从 `DATA` 读，不改全局。
3. 加 golden 测试：用固定 `Data` 渲染，断言目标 section/`chart` 容器存在。
4. CI 加 `node --check`（若装了 node）对提取出的 `<script>` 做语法校验。

**不建议**在没有 golden 测试的情况下重构模板。

## 5. `futex` 用 syscall tracepoint 而不是 kprobe（这是**正确**做法，不是债）

记在这里免得被当成"可以优化"：内核可能在个别调用点内联/复制 `futex_wait`，
基于符号的 kprobe 会漏采；`sys_enter_futex` 对每次系统调用都触发，用
`op & FUTEX_CMD_MASK` 过滤 `FUTEX_WAIT` / `WAIT_BITSET` / `WAIT_REQUEUE_PI` 覆盖完整（含 PI 变体）。
代码注释（`cann.bpf.c` 的 blocking 段落）写的就是这个理由。

## 6. 其它已修项（留作回归对照）

| 问题 | 症状 | 现状 |
|---|---|---|
| `attach` 无信号处理 | Ctrl-C 后 manifest 停在 `running`、无 summary | 已改为 `signal.NotifyContext`，真机验证 `status=complete` |
| span writer 从不 Flush | manifest 事件数恒为 0、崩溃丢尾段 | `consumeRing` 每 2s Flush，采集中即可见 `event_count` |
| on_exit 先 delete 再读 value | 依赖 RCU 延迟释放 | 已先拷贝 `size/kind` 再 delete |
| `blocking_exit` 受开关限制 | 运行中关探针会让深度不归零 | 改为无条件排水 |
| `--metrics-dcmi-ext` 缺 helper | 中止整个采集 | 降级为跳过 + WARN |
| `sample --msprof` 空采集 | 报 `completed` 但只有 1 个点 | 改为 `degraded` + 提示 `--msprof-container` |

## 7. `attach-tracefs` 的 manifest 与 `attach` 不同构

`attach` 写 `started_at` / `ended_at` / `segments` / `artifacts`；
`attach-tracefs` 写的是 `started` / `ended` / `spans` / `events` / `tracefs_root`。

后果：`compare` 只能拿两个 **`attach`** 运行目录做 A/B，传 `attach-tracefs` 的产物会报
`run window unknown (manifest.json missing or empty)`——字段对不上，不是文件缺失。

这类"同一个 run 契约在不同采集后端长得不一样"的问题，验收方式是：任何消费 manifest 的命令
（`compare`、`report`、`diagnose`）都要在两种后端上各跑一次。当前 `report`/`diagnose` 已兼容，
`compare` 未兼容。

## 8. `validate --config` 不参与 profile 目录搜索

`--config` 是**文件路径**，必须给出实际存在的路径（相对当前目录）。
`--profiles-dir` 的搜索路径（`./profiles`、`/opt/cann-ebpf/profiles` …）只用于按名字加载
profile，不作用于 `--config`。在别的目录下写相对路径会直接 `no such file or directory`。

## 9. msprof 导出可离线补做（重要）

`mindstudio_profiler_output/msprof_*.json` 不是采集时实时写的，而是 msprof 退出时导出的。
如果进程被强杀（例如 `docker stop` 直接把整棵树带走），只会留下 `PROF_*/` 原始数据。

**不需要重采**：

```bash
docker run --rm --pull=never --mount type=bind,src=/data/cache,dst=/cache \
  --entrypoint /bin/bash <cann image> -lc '
  source /usr/local/Ascend/ascend-toolkit/set_env.sh >/dev/null 2>&1
  msprof --export=on --output=/cache/msprof-run --summary-format=json'
```

导出后每个 `PROF_*/` 目录下会出现 `mindstudio_profiler_output/msprof_*.json`。
`ops` 只认 `<dir>/mindstudio_profiler_output/`，多设备/多 worker 时用软链接把它们汇到
同一个目录再解析（本次 8 个文件、2,768 万事件，解析耗时约 5 分钟）。

