# 已知限制与技术债

这份文件记录**代码里真实存在、但不会马上修**的问题，以及它们的成因和验收方式。
写下来的目的：避免下一个人把它们当成"已经支持"，也避免重复踩。

---

## 1. tracepoint 读取：一个 CO-RE，两个运行期偏移

**已经是 CO-RE 的部分**：`sched/sched_switch`。它在目标机 BTF 里有
`struct trace_event_raw_sched_switch`，所以 C 侧用 `preserve_access_index` + `bpf_probe_read_kernel`
读字段，clang 生成 CO-RE relocation，加载时由 cilium/ebpf 按目标内核 BTF 改写偏移。

**证明方式**：故意给结构体加 8 字节 padding（编译期 `prev_pid` 会变成 32、`next_pid` 64），
再把加载后的指令 dump 出来：

```text
6: (b7) r1 = 24      # prev_pid：目标内核 BTF 的 24，不是编译进去的 32
14: (b7) r1 = 56     # next_pid：56，不是 64
```

偏移被加载器改写了，说明 relocation 真的生效，而不是"碰巧一样"。

**仍是运行期偏移的部分**：`sched/sched_process_exit` 与 `syscalls/sys_enter_futex`。
目标机 BTF **没有**这两个 tracepoint 的 payload 结构（`grep 'struct trace_event_raw_*'`
有 414 个，但不含这两个），CO-RE 无从 relocation。这两个仍由加载器解析 tracefs
`events/<tp>/format`、把偏移写进 `tp_offsets_map`。

实测（目标机 5.10）：

```text
tp_offsets_map value: 18 00 00 00 | 38 00 00 00 | 18 00 00 00 | 18 00 00 00   # 24/56/24/24
```

**为什么不全用 CO-RE**：CO-RE 只能针对 BTF 里存在的类型做 relocation。内核没编进去的
tracepoint 结构，必须回落到显式偏移——这是内核能力的边界，不是实现偷懒。

**map 定义已全部改为 BTF 风格**：`cann.bpf.c` 8 个、`mem_net.bpf.c` 8 个，`struct bpf_map_def`
已删除。键值类型只写一次，大小由类型推导，结构体改动不会再留下过期的 `key_size`。

**仍然绑定平台的部分**：

1. **uprobe 参数寄存器**：`aclrtMemcpyAsync` 的 size/kind 从 aarch64 的 x3/x4 读。这是
   **用户态 ABI**，不是内核结构布局，CO-RE 帮不上。现在寄存器槽位集中在一处
   （`REG_ARG` / `ARG_MEMCPY_SIZE` / `ARG_MEMCPY_KIND`），并且文件顶部有
   `#if !defined(__TARGET_ARCH_arm64) #error`：换架构会**编译失败**，而不是读出错误的寄存器。
2. **构建参数**：clang 不会给 BPF 目标自动定义 `__TARGET_ARCH_arm64`，必须显式
   `-D__TARGET_ARCH_arm64`，且必须 `-g`（BTF / CO-RE 需要）。已固化为
   `scripts/build-bpf.sh`，避免靠记忆。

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

