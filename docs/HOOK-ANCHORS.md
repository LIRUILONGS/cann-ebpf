# 挂载点清单：每一个钩子锚点是什么、为什么挂、有什么用

本文以**挂载点锚点**为粒度，逐条说明 cann-ebpf 在 host 侧挂了什么、为什么必须挂这里、挂上之后能回答什么问题。

适用范围：Linux aarch64（Ascend 910B2，driver 25.2.1，kernel 5.10）。**全部为 host 侧观测，不含 AI Core 算子执行时间、不含 device 侧 kernel 耗时。**

约定：

- 「锚点」= 内核里真正被打桩的那一个位置。同一锚点可能被多个探针复用。
- 「返回方式」说明数据怎么回到用户态：`map`（BPF hash/array 定期读取）、`ringbuf`（事件流）、`perf`（栈样本）。
- 「失败模式」列出挂不上或数据不完整的真实原因；**不可用一律显式标注，不补 0**。

---

## 0. 总览

| # | 探针组 | 锚点类型 | 锚点数 | 数据回传 | 观测层次 |
|---|---|---:|---:|---|---|
| 1 | CANN host uprobe | `uprobe` / `uretprobe` | 37 函数 × 2 = 74 | ringbuf | host 用户态 C 库 API |
| 2 | host 阻塞归因 | `tracepoint` | 3 | map 累加 | 内核调度 / futex |
| 3 | 驱动层指标 | `kprobe` / `kretprobe` / `tracepoint` | 32（ID 1–33 缺 3） | map 聚合 | 内核驱动模块 |
| 4 | 内核栈采样 | `perf_event`（software cpu-clock） | 按线程 | perf ringbuf | 内核栈回栈 |
| 5 | DCMI 设备指标 | 无 BPF，`ioctl` 到 driver | — | 子进程 stdout JSON | 设备管理接口 |
| 6 | HCCS 被动计数 | 无 BPF，外部命令 | — | 子进程 stdout 文本 | 链路硅后计数器 |
| 7 | procfs / sysfs | 无 BPF，文件读取 | — | 文件读取 | 进程 / 主机资源 |

**为什么整体用 BPF 而不是 LTTng/perf 打点**：CANN 库函数是用户态 `libascendcl.so` / `libhccl.so` 里的符号，既不能用 kprobe（不在内核），也不能靠应用侧埋点（改不了 vLLM）；uprobe 是唯一能在不改业务代码的前提下同时拿到**入口/返回配对与耗时**的机制。驱动层指标同理——`devdrv_dma_map_page` 等符号在内核模块里，只有 kprobe 能挂。

---

## 1. CANN host uprobe（37 个函数锚点）

### 1.1 为什么挂这里

CANN 的 host API（ACL / HCCL）是 vLLM 进程直接调用的库函数。挂 uprobe 于函数入口、uretprobe 于返回，即可得到该次调用的**精确耗时**：

```
entry_ts = bpf_ktime_get_ns()   // uprobe 命中，记录到 inflight map
exit_ts  = bpf_ktime_get_ns()   // uretprobe 命中，取回 entry_ts
dur_ns   = exit_ts - entry_ts
```

**为什么不挂更底层**：挂 `ioctl` 只能看到命令进驱动，看不到 ACL 语义（哪次是 `aclrtSynchronizeStream`、哪次是 `aclrtLaunchKernel`）；挂 AI Core 需要 device 侧能力，属于 msPTI 范畴，不在 host 侧。

**关键语义**：`aclrtSynchronizeStream` 的耗时 = host 线程**等待设备**的时间。这是判断"host 在等设备"最直接的证据——它慢不代表 CPU 慢，代表设备没算完。

### 1.2 锚点清单（按 category）

| category | 锚点符号 | 个数 | 为什么挂 |
|---|---|---:|---|
| `sync` | `aclrtSynchronizeStream`、`aclrtSynchronizeStreamWithTimeout`、`aclrtSynchronizeEvent` | 3 | 直接测量"host 等设备"的阻塞时长；长 = 设备侧未完成或流内有排队 |
| `event` | `aclrtRecordEvent`、`aclrtStreamWaitEvent`、`aclrtQueryEventStatus`、`aclrtQueryEventWaitStatus`、`aclrtQueryEvent` | 5 | 事件同步开销；`QueryEvent*` 高频轮询是 spin-wait 的典型信号 |
| `handle` | `aclrtSetDevice`、`aclrtGetDevice`、`aclrtSetCurrentContext`、`aclrtCreateStream`、`aclrtDestroyStream`、`aclrtCreateEvent`、`aclrtCreateEventWithFlag`、`aclrtResetEvent`、`aclrtDestroyEvent` | 9 | 上下文/句柄生命周期；建流建事件慢通常发生在启动期，不在稳态 |
| `memory` | `aclrtMalloc`、`aclrtFree`、`aclrtMallocHost`、`aclrtFreeHost`、`aclrtHostRegister`、`aclrtHostUnregister`、`aclrtGetMemInfo`、`rtMemGetInfoEx` | 8 | 设备/锁页内存分配；`Malloc`/`Free` 反复出现 = 内存池没命中，会拖慢稳态 |
| `submit` | `aclrtMemcpyAsync`、`aclrtLaunchKernel`、`rtKernelLaunch`、`rtKernelLaunchWithFlagV2`、`rtMemcpyAsync` | 5 | 任务提交。**注意这是异步提交，耗时只含 host 侧入队，不含设备执行** |
| `hccl` | `HcclAllReduce`、`HcclAlltoAll`、`HcclAllGather`、`HcclReduceScatter`、`HcclBroadcast`、`HcclSend`、`HcclRecv` | 7 | 集合通信。同步型调用含等待，是判断通信瓶颈的入口 |

合计 3+5+9+8+5+7 = **37 个函数，74 个探针**（entry + exit）。

### 1.3 挂载方式与作用域

- **锚点定位**：`link.OpenExecutable(libpath)` + `Resolve` 得到符号偏移，`Uprobe(symbol, addr-offset)`。
- **作用域**：`PID = 0`（system-wide 挂载），实际过滤在 BPF 内的 `target_pids` map。这样多个目标进程共享一份 uprobe，拆除成本与目标数无关。
- **按库去重**：同一路径的库只挂一次（`seenLibrary`），多进程共享。
- **不挂的场景**：符号在该库中不存在（`not found`）→ 记 warning，不报错，其余函数继续。

### 1.4 失败模式

| 现象 | 原因 | 报告表现 |
|---|---|---|
| `no uprobe could be attached` | 库路径全部解析失败 / 符号全不存在 | 直接报错退出 |
| 某函数缺失 | 该 CANN 版本没有此符号 | warning + `attachments` 中 `error` 字段 |
| 时长异常为 0 | entry 命中但 exit 未命中（线程内嵌套/提前返回） | `missing_inflight` 计数器增长 |
| ringbuf 丢事件 | 采样率过高 / 缓冲区不足 | `ringbuf_lost` 计入 `dropped_events` |

**边界**：uprobe 只能看到 host 侧函数**在 CPU 上的耗时**。函数内部若被调度让出 CPU，这部分时间仍算在 span 里，但不代表在跑——需要用 §2 的 off-CPU 数据扣除。

---

## 2. host 阻塞归因（3 个 tracepoint 锚点）

### 2.1 为什么挂这里

uprobe 的时长包含"线程被换下 CPU"的时间，光看总时长分不清"在算"还是"在等"。三个 tracepoint 把 span 内的阻塞拆出来：

- `sched_switch`：线程被换下 CPU → off-CPU 时间
- `futex` 进入/退出配对 → futex 等待时间（锁竞争）
- `sched_process_exit`：线程退出时清理累加器，防止 map 泄漏

**为什么必须限定在 CANN 调用内部**：系统级 `sched_switch` 频率极高，全量记录不可行。实现上以**线程 id 为 key**，只有进入过 CANN uprobe 的线程才在 map 里有条目；tracepoint 命中后先查这个 map，没有条目就直接返回，开销接近零。

### 2.2 锚点清单

| 锚点 | 类型 | 作用 |
|---|---|---|
| `tracepoint/sched/sched_switch` | tracepoint | 判断线程进出 CPU；在本线程处于 CANN 调用中时累加 `offcpu_ns` |
| `tracepoint/syscalls/sys_enter_futex` | tracepoint | futex 等待开始，记录时间戳 |
| `tracepoint/syscalls/sys_exit_futex` | tracepoint | futex 等待结束，差值累加到 `futex_ns` |
| `tracepoint/sched/sched_process_exit` | tracepoint | 线程退出时删除状态条目 |

### 2.3 作用

`off_cpu_ns` / `futex_ns` 是 span 事件里的两个字段。用途：

- `off_cpu` 高 → 线程被抢占，瓶颈在 host 调度或 CPU 竞争
- `futex` 高 → 锁竞争（通常是 vLLM 内部 GIL/锁）
- 两者都低但 span 长 → **真的在等设备**（结合 §1.2 的 `sync` 类）

这是把"慢"拆成"在算 / 在抢 CPU / 在等锁 / 在等设备"四类的关键。

### 2.4 失败模式

- 需要 `CONFIG_FTRACE` + tracefs 可写；无权限时整组跳过并 warning。
- futex 配对缺失（异常返回路径）→ 该次 futex 等待不计入，`futex_ns` 偏小。

---

## 3. 驱动层指标（32 个探针）

### 3.1 为什么挂这里

CANN host API 之下是**内核驱动模块**（`davinci`、`devmm`、`hdcdrv`、`trs` 等）。驱动层卡住时，host API 会跟着变慢，但 uprobe 只知道"函数慢"，不知道慢在驱动哪个阶段。kprobe 直接挂在驱动符号上，把这段拆开。

**这一层回答的是「CANN 调用慢，是慢在驱动排队/拷贝/等锁？」** —— 不等同于设备执行慢。

### 3.2 五种采集模式

BPF 侧用 4 种 mode 决定 entry 时读什么：

| mode | 含义 | entry 时读取 |
|---|---|---|
| `LATENCY` | 只测耗时 | 无额外参数 |
| `IOCTL` | 关联 syscall 的 cmd/fd | 从 `ioctl_pending` map 取 |
| `SIZE_ARG` | 读第 N 个寄存器参数当字节数 | `regs->regs[arg_index]` |
| `SIZE_VMA` | 参数是 `vm_area_struct*`，读 `vm_end - vm_start` | `bpf_probe_read_kernel` 读偏移 0/8 |
| `DEV_ARG` | 从 ioctl 参数读设备号，实现分卡 | 见 §3.6 |

### 3.3 锚点清单（32 个，按 Group）

| Group | 锚点符号 | 模式 | 产的指标 | 为什么挂 |
|---|---|---|---|---|
| `ioctl` | `drv_ascend_intf_ioctl`、`devmm_svm_ioctl`、`hdcdrv_ioctl`、`trs_ioctl` | IOCTL | `npu_ioctl_total`、`npu_ioctl_latency_ns` | 命令在驱动入口的排队/拷贝/等锁；附 cmd/fd 标签可区分命令类型 |
| `hdc_send` | `hdcdrv_send`、`hdcdrv_msg_chan_send`、`hdcdrv_copy_sq_desc_to_remote` | LATENCY | `npu_hdc_send_total`、`npu_hdc_submit_total`、`npu_hdc_latency_ns` | host→device 通道发送；**不是 device 间 HCCS** |
| `hdc_recv` | `hdcdrv_recv` | LATENCY | `npu_hdc_recv_total`、`npu_hdc_latency_ns` | device→host 回传 |
| `hdc_submit` | `hdcdrv_get_w_sq_desc`、`hdcdrv_copy_sq_desc_to_remote` | LATENCY | `npu_hdc_submit_total`、`npu_hdc_latency_ns` | 提交队列描述符获取/复制，反映门铃前的队列压力 |
| `hdc_alloc` | `hdccom_alloc_mem` | SIZE_ARG(1) | `npu_hdc_alloc_ops_total` | 通道内存分配频次 |
| `task_submit` | `devdrv_msg_ring_doorbell`、`devdrv_set_sq_doorbell` | LATENCY | `npu_task_submit_total`、`npu_task_doorbell_total`、`npu_task_wait_ns` | 任务提交门铃。**submit 与 done 的速率差 = 设备在积压** |
| `task_done` | `devdrv_dma_done_task` | LATENCY | `npu_task_done_total` | 任务完成回调；与 submit 配对看排队深度 |
| `dma_map` | `devdrv_dma_map_page`、`devdrv_dma_map_single`、`dma_map_page_attrs`、`iommu_dma_map_page` | SIZE_ARG(3/3/3/3 或 2) | `npu_dma_map_ops_total`、`npu_dma_map_bytes`、`npu_dma_map_latency_ns` | 地址映射。**频繁小映射会拖首 token** |
| `dma_unmap` | `devdrv_dma_unmap_page`、`dma_unmap_page_attrs`、`iommu_dma_unmap_page` | SIZE_ARG(2) | `npu_dma_unmap_ops_total`、`npu_dma_unmap_bytes`、`npu_dma_unmap_latency_ns` | 反向解映射 |
| `iova_alloc` | `alloc_iova`、`alloc_iova_fast`、`iommu_dma_alloc_iova` | SIZE_ARG(1) | `npu_iova_alloc_free`、`npu_iova_latency_ns` | IOVA 虚拟地址分配 |
| `iova_free` | `free_iova`、`free_iova_fast` | LATENCY | `npu_iova_alloc_free`、`npu_iova_latency_ns` | IOVA 释放；alloc/free 不平衡 = 地址空间碎片 |
| `svm_alloc` | `devmm_svm_mmap` | SIZE_VMA(1) | `npu_svm_alloc_ops_total`、`npu_svm_alloc_bytes` | 统一虚拟内存映射建立 |
| `svm_free` | `devmm_svm_munmap` | SIZE_VMA(1) | `npu_svm_free_ops_total`、`npu_svm_free_bytes` | 反向解映射 |
| `xsmem_alloc` | `ioctl_xsmem_block_alloc` | LATENCY | `npu_xsmem_alloc_ops_total`（bytes 不可用） | 共享内存块分配；本内核无 `xsmem_alloc` 符号，实际入口是 ioctl 子处理函数，参数为结构体指针，故只取 ops/延迟 |
| `xsmem_free` | `ioctl_xsmem_block_free` | LATENCY | `npu_xsmem_free_ops_total`（bytes 不可用） | 共享内存块释放 |
| `xsmem_pool_alloc` | `ioctl_xsmem_pool_register` | LATENCY | `npu_xsmem_pool_ops_total`（bytes 不可用） | 内存池注册（近似 pool 分配） |
| `xsmem_pool_free` | `ioctl_xsmem_pool_unregister` | LATENCY | `npu_xsmem_pool_ops_total`（bytes 不可用） | 内存池注销（近似 pool 归还） |
| `mmap` | `sys_enter_mmap` | SIZE_ARG(1) | `npu_mmap_ops_total`、`npu_mmap_bytes` | 用户态 mmap 系统调用；**必须 fd 解析到 `/dev/davinci*` 才计入** |

**ID 是 Go/C 的 ABI，不能重编号**（`driver_metrics.bpf.c` 注释明确）。ID 3 空置是历史预留，所以实际是 **32 个探针占 32 个 ID，ID 区间 1–33**。其中 31 个是 kprobe/kretprobe 对，1 个（ID 33 `sys_enter_mmap`）是 tracepoint——它没有配对返回探针，因为 mmap 的字节数在入口就能拿到。

### 3.4 关键的三个设计决定

**① ioctl 的 cmd/fd 靠 tracepoint 预先记下**
kprobe 挂在 `hdcdrv_ioctl` 时，寄存器里没有原始 cmd。所以额外挂 `syscalls/sys_enter_ioctl`，把 `(tid → cmd, fd)` 存进 `ioctl_pending` map；kprobe 命中时按 tid 取回。有效性窗口 **2 秒**（超过则丢弃，防止陈旧数据串味）。`sys_exit_ioctl` 负责删除条目。

**② mmap 只统计 NPU 节点**
`sys_enter_mmap` 会看到全部匿名映射。BPF 侧无法解析 fd → 路径，因此只记录 `fd`；用户态再把 `fd` 解析成 `/dev/davinciN`，解析不到就丢弃（`device=unknown` 直接 `continue`）。这就是为什么 `npu_mmap_bytes` 可能比真实 mmap 总量小。

**③ `SizeVerified` 标记决定字节数是否可信**
部分内核符号（如 `dma_map_page_attrs`、`alloc_iova`、`devmm_svm_mmap`）的 size 参数位置经过实际验证（`SizeVerified: true`）；未验证的位置**仍然计数**，但 `_bytes` 指标标记 `unavailable`，原因是 `size_signature_unverified` —— 宁可缺一个字节数，也不给错的。

### 3.5 挂载前先做符号盘点

加载前读 `/proc/kallsyms`，对 33 个候选符号做存在性与唯一性检查：

| 盘点结果 | 处理 | 指标状态 |
|---|---|---|
| 存在且唯一 | 正常挂载 | `available` |
| 不存在 | 从 collection 剔除，不尝试挂 | `unavailable` + `symbol_not_found: no t/T entry for <sym>` |
| 出现在多个模块 | 剔除（cilium/ebpf 的 kprobe API 无法指定模块） | `unavailable` + `ambiguous_kernel_symbol: <sym> has N function entries in modules ...; skipped` |

**为什么要提前盘点**：cilium/ebpf 批量设置 `AttachTo` 时，只要有一个符号歧义就会让整个 collection 加载失败。所以先剔除有问题的探针，挂载时显式逐个 `link.Kprobe`，让失败局部化。

### 3.6 分卡：从 ioctl 参数读设备号

驱动层指标默认只能归到 `davinci_manager`，因为 **8 张卡的所有 ioctl 都走同一个 `/dev/davinci_manager` fd，没有 per-device fd**。因此 fd→设备号的推断永远无法分卡，只能读 ioctl 参数。

实现要点（`drv_ascend_intf_ioctl`，ID 1，`DEV_ARG` 模式）：

| 环节 | 做法 | 为什么 |
|---|---|---|
| 取参数指针 | 由 `sys_enter_ioctl` tracepoint 把 `arg` 存进 `ioctl_pending`，不读 kprobe 的 x2 | 该符号也被内核内部以不同的 x2 调用，直接读寄存器会得到错误的指针 |
| 读设备号时机 | **读「上一次」同 (tid, cmd) 的参数缓冲**，不在本次调用内读 | 设备号由内核异步写入：在 entry 和 kretprobe 读，实测 100% 得到 0 |
| 校验 | `dev <= 1024` 且参数缓冲第 2 个字是有效用户态指针 | 未填充的缓冲全为 0，若当作设备 0 会让所有调用看起来都在 0 卡 |
| 绑定缓存 | `tid_dev`（LRU）记住线程→设备，`prev_arg` 按 `(tid, cmd)` 记住上次指针 | 线程长期绑定单卡；按 cmd 建键可避免读到其他命令的缓冲 |
| 非零优先 | 学到的非零设备号不被 0 覆盖，0 只在从未见过非零时采用 | 工作线程也会向 0 卡发协调 ioctl，0 不得覆盖真实卡号 |

实测（910B2，orinfer 在跑，60s 窗口，`npu_ioctl_total` 计数份额）：

```
davinci0 16.3%   davinci1 12.0%   davinci2 12.0%   davinci3 12.0%
davinci4 12.0%   davinci5 12.0%   davinci6 12.0%   davinci7 12.0%
```

1–7 各 12% 完全均匀，0 卡略高，符合「每卡一个工作线程 + 0 卡承担协调」的实际形态。

可观测性：`npu_driver_dev_arg_read_ok_total`（直读成功）、`_cache_hit_total`（用绑定）、`_read_fail_total`（既没读到也没绑定）；标签 `device_source` 区分 `bpf_ioctl_arg` 与 `fd_guess`，`confidence=high` 仅用于参数直读成功的样本。

**已知限制**：进程刚启动、尚未学到绑定时，少量早期调用会落在 0 卡；窗口越长越收敛。未经参数直读的样本不会编造设备号，仍标 `fd_guess`。

### 3.7 直方图与聚合

- 每条 (probe_id, cmd, tgid, tid, fd, cgroup_id) 一个 `counts` 条目 + 一个 `histograms` 条目。
- 直方图 16 桶，上界 1µs → 100ms（`driverHistogramBounds`）；超过 100ms 落在隐式 `+Inf`，只体现在 `Count`，不出现在 `Counts`。
- `stats` map 记录 `entries` / `exits` / `update_errors` / `missing_inflight` / `count_drops` / `hist_drops` / `pending_drops`——这些就是报告里"采集器健康"子矩阵的数据源。**先确认这里没有异常增长，再看其它指标。**

---

## 4. 内核栈采样（perf_event 锚点）

### 4.1 为什么挂这里

火焰图需要**内核调用栈**。BPF 提供 `bpf_get_stackid()`，但需要有触发点；用 software `cpu-clock` perf event 按频率采样，即可在命中时抓当前栈。

### 4.2 锚点配置

```
Type    = PERF_TYPE_SOFTWARE
Config  = PERF_COUNT_SW_CPU_CLOCK
Sample  = frequency_hz            (默认 99，上限 999)
Bits    = PerfBitFreq | PerfBitInherit | PerfBitDisabled
        | PerfBitExcludeUser | PerfBitExcludeHv
```

**为什么 `ExcludeUser`**：只采内核态才能保证 `bpf_get_stackid` 从合法寄存器构出内核栈；采到用户态时寄存器状态不可靠，会产出无意义栈。
**为什么 `ExcludeHv`**：虚拟机/超管时间不代表真实内核路径。

### 4.3 边界（写进报告必须带）

- 这是**采样**，不是计时。宽方块 = "CPU 常在这条路径上"，不是"精确耗时"。
- **不含 AI Core 算子**：算子在 device 上跑，host 内核栈看不到。
- `NPUFramePct` 是按帧样本加权的占比，**不是栈命中率**。
- 频率越高开销越大；99 Hz 是默认平衡点。

---

## 5. DCMI 设备指标（无 BPF）

### 5.1 为什么不用 BPF

设备健康/功耗/温度/ECC 这些数据在**设备管理固件**里，不经过任何 host 内核函数。唯一的出口是 DCMI 用户态库 `libdcmi.so`。BPF 在这里无用武之地。

### 5.2 实际锚点

外部 helper `dcmi_probe`（`m3/dcmi_probe/dcmi_probe.c`），静态编译，通过 `CANN_DCMI_PROBE` 或 `PATH` 查找，调用 DCMI C API 后输出 JSON 到 stdout。

调用的 API：

| API | 产出的字段 | 为什么用它 |
|---|---|---|
| `dcmi_get_card_list` + `dcmi_get_device_num_in_card` | 设备枚举 | 不能假设 8 卡固定 |
| `dcmi_get_device_chip_info_v2` | `name` | 芯片型号 |
| `dcmi_get_device_utilization_rate` | `aicore_pct`、`aivector_pct`、`aicpu_pct`、`ctrlcpu_pct` | 算力利用率；长期低但请求排队 = 瓶颈不在算力 |
| `dcmi_get_device_frequency` | `aicore_clock_mhz`、`hbm_clock_mhz`、`vectorcore_clock_mhz`、`ctrlcpu_clock_mhz`、`aicore_clock_max_mhz`、`aicore_clock_ratio` | **降频**是性能突降的头号嫌疑；与 `aicore_clock_max_mhz` 对比看是否掉频 |
| `dcmi_get_device_hbm_info` | `hbm_used_mb`、`hbm_free_mb`、`hbm_total_mb`、`hbm_bandwidth_util_pct` | 显存水位 + 是否被 HBM 带宽限制 |
| `dcmi_get_device_temperature` / `dcmi_get_device_sensor_info` | `temp_c`、`soc_temp_c`、`hbm_temp_c`、`ndie_temp_c`、`sfp_temp_c` | 温度；与频率叠图看热降频 |
| `dcmi_get_device_power_info` | `power_w` | 功耗；功耗墙也会触发降频 |
| `dcmi_get_device_voltage` | `voltage_v` | 电压波动 |
| `dcmi_get_device_health` | 健康状态 | 状态量，**不画折线** |
| `dcmi_get_device_ecc_info` | ECC 计数 | 双比特 ECC 优先处理 |
| `dcmi_get_device_errorcode_v2` | 错误码 | 设备级错误 |
| `dcmi_pcie_link_error_info` | `pcie_ecrc_errors_total`、`pcie_lcrc_errors_total`、`pcie_retry_total`、`pcie_rx_errors_total`、`pcie_tx_errors_total` | PCIe 链路错误；累计 counter 看是否增长 |
| `dcmi_get_device_info` | 其余静态信息 | 补充 |

### 5.3 为什么这个设计

- **不链接 libdcmi 进主二进制**：主程序 `CGO_ENABLED=0` 静态编译，目标机零依赖；DCMI 必须动态链接，所以隔离成独立 helper。
- **失败不影响其他采集**：helper 缺失 → 只有 DCMI 指标 unavailable，其它照常。
- **`-8255` 特殊处理**：`vectorcore_clock_mhz` 在 910B2 上返回 `-8255`（不支持），已**直接省略该字段**，而不是写 `-8255` 污染数据。

### 5.4 失败模式

| 现象 | 原因 |
|---|---|
| `dcmi_probe not found in PATH` | helper 未安装且未设 `CANN_DCMI_PROBE` |
| 某设备无数据 | `dcmi_get_device_*` 返回非 0，stderr 记 `dcmi_probe: warning: device N <name> failed: <ret>` |
| 字段缺失 | 该型号不支持（如 VectorCore 频率） |

---

## 6. HCCS 被动计数（无 BPF）

### 6.1 为什么不用 BPF

HCCS 链路统计是**硅后硬件计数器**，由设备固件维护。BPF 挂不到，`hccs-bw` 那种主动 profiling 命令又会干扰业务，所以走 `npu-smi info -t hccs -i N -c 0` 的**被动读计数**。

### 6.2 锚点与字段

一次调用返回一个 block，内含数组：

| 数组 | 含义 | 注意 |
|---|---|---|
| `HealthStatus` | 链路健康 | 原始字符串 |
| `LaneMode` | lane 模式 | **raw 值，无单位**，不要换算 |
| `LinkSpeed` | 链路速率 | **raw 值，无单位**，不要换算成 GB/s |
| `LinkLaneList` | 逻辑 lane 映射 | 与硬件拓扑核对 |
| `TxPackets` / `RxPackets` / `TxBytes` / `RxBytes` | 流量 | 累计 counter，**必须转 Δ/s** |
| `RetryCount` / `ErrorCount` | 重传/错误 | **应长期为 0**，非 0 优先查链路 |

### 6.3 关键设计

- **lane 数动态推导**：`laneCount = max(各数组长度)`，不硬编码 7。910B2 当前报 7，换机型会自动适配。
- **不做单位换算**：`LinkSpeed` / `LaneMode` 的 CLI 文档没定义单位，转换成 GB/s 就是编数据。
- **`nil` 不等于 0**：`HCCSLane` 的数值字段全是指针（`*int64`），来源没报就是 `nil`，渲染成 `NA`。这与"报了但是 0"在语义上完全不同——`retry=0` 是健康证据，`retry=nil` 是没采到。
- **每卡一个 npu-smi 进程**：8 卡就是 8 个进程，默认间隔 30s；10s 只允许显式诊断时用（`--npu-smi-ext` 在 5s 间隔下会因 7 个子命令/卡触发 `context canceled`，是采样过密，非 bug）。

---

## 7. procfs / sysfs（无 BPF）

### 7.1 为什么不用 BPF

进程 RSS、fd 数、上下文切换、主机 CPU/load/pressure 这些**内核已经维护好并在 `/proc`、`/sys` 暴露**。再挂 BPF 重复统计，代价高且不准。直接读文件是正确选择。

### 7.2 锚点

| 来源 | 指标族 | 作用 |
|---|---|---|
| `/proc/<pid>/stat`、`/proc/<pid>/status` | CPU 时间、线程数、上下文切换、RSS | 解释 host 侧阻塞与调度抖动 |
| `/proc/<pid>/io`、`/proc/<pid>/fd` | 读写字节、fd 数 | IO 压力、描述符泄漏 |
| `/proc/vmstat`、`/proc/meminfo` | 缺页、内存水位、swap | 内存压力与分配抖动 |
| `/proc/pressure/*` | CPU/memory/IO pressure | PSI：直接反映资源争抢导致的停等 |
| `/proc/loadavg`、`/proc/stat` | load、runnable、总任务数 | 主机 CPU 竞争 |
| `/proc/net/dev` | 网络收发、丢包、错误 | 网络侧干扰 |
| `/sys/class/thermal/*` | 主机温度 | 主机热状态 |

---

## 8. 常见误读（每条都对应过真实报告）

| 误读 | 实际含义 |
|---|---|
| "`aclrtLaunchKernel` 耗时长 = 算子算得慢" | 提交是**异步**的，耗时只含 host 入队。算子执行时间在 device，host 侧看不到 |
| "`aclrtSynchronizeStream` 慢 = CPU 慢" | 相反，它慢恰恰说明 host 在**等设备**返回 |
| 把 `npu_hdc_*` 当 HCCS | `hdc_*` 是 host↔device 通道，HCCS 是 device↔device 链路，两者无关 |
| 把 `npu_ioctl_latency_ns` 慢当设备慢 | ioctl 慢是驱动入口排队/拷贝/等锁，设备可能很闲 |
| HCCS `LinkSpeed` 换算成 GB/s | 无单位定义，换算即编造 |
| `npu_mmap_bytes` 比 `mmap` 总量小就认为采漏 | 设计如此：只有 fd 能解析到 `/dev/davinci*` 才计入 |
| 驱动 `_bytes` 为空就是没采到 | 可能是 `size_signature_unverified`，计数正常、字节数故意不给 |
| `ambiguous_kernel_symbol` 当 bug | 同名符号在多个模块，cilium/ebpf 无法指定模块，跳过是正确行为 |
| 火焰图宽块 = 该函数耗 CPU 多 | 采样近似，只说明"常在这条路径上"，且**不含 AI Core** |
| 靠 fd 就能把驱动指标分到 8 张卡 | 8 卡共用一个 `/dev/davinci_manager` fd，fd 推断只能得到 `davinci_manager`；必须读 ioctl 参数里的设备号 |
| ioctl 入口或返回时就能读到设备号 | 设备号由内核异步写入，entry/kretprobe 读实测全为 0；要读「上一次」同一 (tid, cmd) 的缓冲 |
| 驱动指标里出现 `davinci0` 很多就是全部堆在 0 卡 | 未填充缓冲的 0 会被误当设备 0；要看 `device_source` 与 1–7 卡份额是否均匀 |
| `NPUFramePct` 当栈命中率 | 是按帧样本加权的占比，语义不同 |

---

## 9. 锚点 × 指标 × 图 对应

| 图 / 视图 | 依赖的锚点组 |
|---|---|
| 线程时间轴、延迟散点、TopN、延迟 CDF、延迟热图、次秒偏移热图、函数分位带、尾 cohort | §1 CANN uprobe（+ §2 提供 off-CPU/futex） |
| host 观测视图 / off_cpu | §1 + §2 |
| 内核栈火焰图 | §4 perf_event |
| 指标矩阵 · 驱动 hook | §3 kprobe / kretprobe / tracepoint |
| 指标矩阵 · DCMI 设备 | §5 DCMI helper |
| 指标矩阵 · HCCS 链路 | §6 npu-smi 被动计数 |
| 指标矩阵 · 进程 / 主机 | §7 procfs / sysfs |
| 指标矩阵 · Orinfer | 进程内 Prometheus `/metrics`（无锚点） |
| 设备四象限 / 设备忙率 | msPTI `device.jsonl`（device 侧，非 host 锚点） |

---

## 10. 参考

- BPF 源码：`internal/probes/bpf/cann.bpf.c`（§1 §2）、`internal/metrics/bpf/driver_metrics.bpf.c`（§3）、`internal/stacks/bpf/stack_probe.bpf.c`（§4）、`m3/dcmi_probe/dcmi_probe.c`（§5）
- 挂载实现：`internal/probes/run.go`（uprobe）、`internal/metrics/driver_ebpf_linux.go`（kprobe + 符号盘点）、`internal/stacks/collector_linux.go`（perf）
- 指标清单：`docs/METRICS-CATALOG.md`、`docs/DRIVER-METRICS.md`、`docs/DCMI-HCCS-METRICS.md`
- 图表覆盖：`docs/METRICS-CHART-COVERAGE.md`、`docs/METRICS-HOOKS.md`

## 11. 采集正确性验证（bpftrace 生产实测）

验证方法：在目标机安装 `bpftrace 0.14.1`，对同一内核符号用**绝对地址**挂 kprobe
（模块符号用名字会报 not traceable，必须用 `/proc/kallsyms` 里的地址），
与采集器**同窗口**并行计数，再按符号比对。

### 11.1 驱动层

60 秒对齐窗口，20 个符号全部吻合（比值 0.915–1.056）：

| 符号 | bpftrace | 采集器 entries | 比值 |
|---|---:|---:|---:|
| drv_ascend_intf_ioctl | 260,815 | 242,770 | 1.015 |
| trs_ioctl | 252,912 | 235,872 | 1.017 |
| hdcdrv_ioctl | 66,713 | 58,810 | 0.962 |
| devdrv_dma_unmap_page | 246,576 | 230,323 | 1.019 |
| iommu_dma_unmap_page | 247,382 | 231,743 | 1.022 |
| hdcdrv_send / recv / submit | 21,384–21,492 | 19,200 | 0.975–0.979 |
| hdccom_alloc_mem | 27,476 | 24,967 | 0.991 |
| devdrv_msg_ring_doorbell | 22,242 | 19,743 | 0.968 |
| devdrv_set_sq_doorbell | 26,523 | 24,095 | 0.991 |
| alloc_iova / alloc_iova_fast | 876 / 1,872 | 848 / 1,808 | 1.05 |

BPF 内部账本同样自证无丢失：`counted == entries == exits`，
`count_drops`/`hist_drops`/`missing_inflight`/`update_errors` 全为 0。

**重要提醒**：这些函数的调用量**极度突发**。同一符号两次 8 秒窗口实测可差 5 倍
（trs_ioctl 一次 58,976、一次 11,826）。因此短窗口对比会得到 20%–70% 的假差异；
验证必须用 ≥60 秒窗口，否则会把"流量抖动"误判为"采集丢数"。

新增的按探针账本指标（可用于随时自检）：

| 指标 | 含义 |
|---|---|
| `npu_driver_probe_entries_total` | 该探针被进入的次数 |
| `npu_driver_probe_exits_total` | 返回次数（应为 entries 的 ~100%） |
| `npu_driver_probe_counted_total` | 真正写入计数 map 的次数（应等于 exits） |

三者出现缺口时可定位：entries 少 = 挂载点/过滤问题；exits 少 = kretprobe 丢失；counted 少 = map 写入失败。

### 11.2 DCMI 与 npu-smi 交叉

8 次交替采样取均值：

| 项 | 最大偏差 | 结论 |
|---|---|---|
| 温度 | 0.4 °C | 准确 |
| 显存 | ~140 MB / 60 GB（0.2%） | 准确 |
| 功耗 | 8.3 W / ~115 W（7%） | 采样时刻差，可接受 |
| AICore | 10 个百分点 | 两者统计窗口不同，不可逐点对比 |

### 11.3 HCCS

8 卡 × 7 lane = 56 条 (device, lane) 序列齐全；计数与 `npu-smi info -t hccs`
同量级同分布；retry/error 双方均为 0。

### 11.4 确认为 0 调用（非采集故障）

`devmm_svm_ioctl`、`dma_map_page_attrs`、`dma_unmap_page_attrs`、`free_iova`、
`free_iova_fast`：bpftrace 与采集器双向一致为 0，属该内核/负载未调用。
