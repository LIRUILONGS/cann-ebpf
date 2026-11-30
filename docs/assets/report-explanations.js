/* 报告页指标说明：按数据文件名为键，值为 HTML 片段 */
window.CANN_EXPLANATIONS = {
  /* ---------------- host span ---------------- */
  "spans-band.json":
    "<p><b>是什么</b>：把 610 秒切成 60 个时间桶，每个桶计算 host span 的 p50 / p95 / p99 耗时。</p>" +
    "<p><b>怎么看</b>：三条线分别代表典型值、长尾起点、极端尾延迟；某桶 p99 突然抬高，说明那一小段时间里有慢调用。</p>" +
    "<p class='note'><b>注意</b>：纵轴是对数刻度，p50 只有 9 µs 量级，和 p99 差两三个数量级，线性轴会看不见。</p>",
  "spans-summary.json":
    "<p><b>是什么</b>：整段采集的 host span 汇总——总数、窗口、p50/p95/p99/max、总耗时、off-CPU 与 futex 时间。</p>" +
    "<p><b>怎么看</b>：先看 p50 判断常态，再看 p99/max 判断长尾；off-CPU 占总耗时比例高，说明时间大量花在等锁/等调度，而不是在 CPU 上跑。</p>" +
    "<p class='note'><b>注意</b>：这是 host 侧函数耗时，不是 AI Core 算子执行时间。</p>",
  "spans-functions.json":
    "<p><b>是什么</b>：按 CANN 函数聚合的调用次数、累计耗时和分位数，按累计耗时排序。</p>" +
    "<p><b>怎么看</b>：条越长，这个函数在 host 侧占的时间越多；再结合调用次数判断是“调用频繁”还是“单次很慢”。</p>" +
    "<p class='note'><b>注意</b>：累计耗时受调用次数影响，`aclrtDestroyEvent` 这类高频短调用也会排到前面，不代表它慢。</p>",
  "spans-heatmap.json":
    "<p><b>是什么</b>：横轴时间桶、纵轴函数，格子颜色是该函数在该时间桶的 p95 耗时。</p>" +
    "<p><b>怎么看</b>：找颜色突变的横条，说明这个函数在某段时间变慢；对比不同函数，能看出慢是全局的还是局部的。</p>" +
    "<p class='note'><b>注意</b>：空格子表示该时间段没有采样，不是 0。</p>",
  "spans-cdf.json":
    "<p><b>是什么</b>：全部 host span 的延迟累积分布（CDF），横轴延迟、纵轴累计百分比。</p>" +
    "<p><b>怎么看</b>：曲线在低延迟处陡升，说明绝大多数调用很快；右侧长尾越厚，慢调用占比越高。</p>" +
    "<p class='note'><b>注意</b>：横轴为对数刻度，用于同时展示 µs 和 ms 两个量级。</p>",
  "v-treemap.json":
    "<p><b>是什么</b>：按 host 函数累计耗时画矩形树图，面积越大占比越高。</p>" +
    "<p><b>怎么看</b>：快速定位 host 侧时间主要被哪些函数吃掉。</p>" +
    "<p class='note'><b>注意</b>：这是 host 函数聚合，属于推断视图，不是设备算子级耗时；报告里明确标注 confidence=inferred。</p>",
  "spans-lanes.json":
    "<p><b>是什么</b>：每个 host 线程（TID）的 span 数量和 p95 耗时。</p>" +
    "<p><b>怎么看</b>：某个线程数量或 p95 明显偏离其他线程，说明负载不均或该线程被阻塞。</p>" +
    "<p class='note'><b>注意</b>：线程号只在本次 run 内有效，跨 run 不能直接对比。</p>",
  "v-offcpu.json":
    "<p><b>是什么</b>：host 线程离开 CPU 的时长分布（off-CPU），按区间分桶统计。</p>" +
    "<p><b>怎么看</b>：大量样本落在 0.1–10 ms，说明线程经常被调度走或等锁；futex 段单独标记等锁时间。</p>" +
    "<p class='note'><b>注意</b>：报告生成时已截断，图中是 1,625 / 423,681 行抽样，比例近似而非全量。</p>",
  "v-cohort.json":
    "<p><b>是什么</b>：把 span 分成“慢 cohort”（高于 p99 阈值）和“典型 cohort”，对比两类里各函数/类别的占比。</p>" +
    "<p><b>怎么看</b>：某个函数在慢 cohort 里占比远高于典型 cohort，它就是尾延迟的主要来源。</p>" +
    "<p class='note'><b>注意</b>：这是相关性对比，不是因果证明，需要结合 span 明细确认。</p>",
  "stacks.json":
    "<p><b>是什么</b>：99 Hz perf_event 采样的 host 内核栈，取“self 帧”出现次数排名。</p>" +
    "<p><b>怎么看</b>：`native_queued_spin_lock_slowpath`、`sync_icache_aliases` 这类帧高，说明内核在自旋锁或 uprobe 指令复制上花时间。</p>" +
    "<p class='note'><b>注意</b>：样本数是“采样命中次数”，不是请求数，也不代表精确耗时；不含用户态 Python/PyTorch 栈。</p>",
  "spans-scatter.json":
    "<p><b>是什么</b>：每个 host span 一个点，横轴时间、纵轴延迟，按调用类别着色。</p>" +
    "<p><b>怎么看</b>：找竖直的“点墙”，代表某一时刻集中出现慢调用；颜色区分是 sync、memory 还是 hccl。</p>" +
    "<p class='note'><b>注意</b>：为控制体积抽样 6,027 / 424,737 个点，纵轴为对数刻度。</p>",

  /* ---------------- DCMI ---------------- */
  "m-npu_aicore_utilization_ratio.json":
    "<p><b>是什么</b>：AI Cube（矩阵计算单元）利用率，8 张卡各一条线。</p>" +
    "<p><b>怎么看</b>：持续接近 0 说明算力大量空闲；接近 100% 说明 AICore 打满，瓶颈可能在算力。</p>" +
    "<p class='note'><b>注意</b>：DCMI 10 秒周期快照，瞬时峰值可能被漏采；利用率高不等于算子效率高。</p>",
  "m-npu_aicore_clock_mhz.json":
    "<p><b>是什么</b>：AICore 当前工作频率（MHz）。</p>" +
    "<p><b>怎么看</b>：频率被压到低位而利用率又高，可能是功耗/温度触发的降频；频率稳定说明没有热降频。</p>" +
    "<p class='note'><b>注意</b>：不同卡、不同负载档位频率不同，不能只用频率判断性能。</p>",
  "m-npu_aivector_utilization_ratio.json":
    "<p><b>是什么</b>：AI Vector（向量计算单元）利用率。</p>" +
    "<p><b>怎么看</b>：向量类算子为主时，这项应明显高于 0；长期为空说明负载以矩阵类为主或空闲。</p>" +
    "<p class='note'><b>注意</b>：与 AICore 利用率分开看，两者负载类型不同。</p>",
  "m-npu_aicpu_utilization_ratio.json":
    "<p><b>是什么</b>：AI CPU 利用率，负责算子调度和部分控制逻辑。</p>" +
    "<p><b>怎么看</b>：AICPU 长期打满可能成为下发瓶颈，表现为 AICore 等任务。</p>" +
    "<p class='note'><b>注意</b>：本 run 中 AICPU 基本空闲，属于正常现象。</p>",
  "m-npu_ctrlcpu_utilization_ratio.json":
    "<p><b>是什么</b>：Control CPU 利用率，处理驱动/管理面任务。</p>" +
    "<p><b>怎么看</b>：异常升高可能与驱动、管理面操作频繁有关。</p>" +
    "<p class='note'><b>注意</b>：数值通常很低，少量抖动不用紧张。</p>",
  "m-npu_hbm_used_ratio.json":
    "<p><b>是什么</b>：HBM 显存使用率（已用 / 总量）。</p>" +
    "<p><b>怎么看</b>：模型权重和 KV Cache 常驻，通常维持高位；突然下降可能是进程重启或释放。</p>" +
    "<p class='note'><b>注意</b>：高位不等于泄漏，要结合进程 RSS 和业务请求量看。</p>",
  "m-npu_hbm_bandwidth_util_ratio.json":
    "<p><b>是什么</b>：HBM 带宽利用率。</p>" +
    "<p><b>怎么看</b>：带宽打满时，算子会等数据，表现为算力利用率上不去；这是典型的 memory-bound 信号。</p>" +
    "<p class='note'><b>注意</b>：DCMI 给的是采样快照，短时尖峰可能被平均掉。</p>",
  "m-npu_hbm_used_bytes.json":
    "<p><b>是什么</b>：HBM 已用容量（GiB）。</p>" +
    "<p><b>怎么看</b>：和模型规模、batch、KV Cache 对得上；持续增长要排查缓存/泄漏。</p>" +
    "<p class='note'><b>注意</b>：不同卡之间应当接近，明显不一致说明负载或显存分配不均。</p>",
  "m-npu_hbm_temperature_celsius.json":
    "<p><b>是什么</b>：HBM 温度（°C）。</p>" +
    "<p><b>怎么看</b>：持续接近阈值会触发降频甚至降级，需要结合 AICore 频率一起看。</p>" +
    "<p class='note'><b>注意</b>：短时波动正常，关注趋势和最高点。</p>",
  "m-npu_power_watts.json":
    "<p><b>是什么</b>：单卡功耗（W），8 张卡各一条线。</p>" +
    "<p><b>怎么看</b>：功耗随负载上升；功耗高但利用率低，可能是空转或内存瓶颈；功耗被压住且频率下降，可能是功耗墙。</p>" +
    "<p class='note'><b>注意</b>：待机功耗也有 100 W 左右，不能把“有功耗”当成“在算”。</p>",
  "m-npu_temperature_celsius.json":
    "<p><b>是什么</b>：芯片温度（°C）。</p>" +
    "<p><b>怎么看</b>：与 HBM 温度、频率一起看；高温 + 降频 = 散热或环境问题。</p>" +
    "<p class='note'><b>注意</b>：不同卡位置风道不同，卡间有几度差异正常。</p>",
  "m-npu_voltage_volts.json":
    "<p><b>是什么</b>：芯片工作电压（V）。</p>" +
    "<p><b>怎么看</b>：通常稳定在 0.8 V 左右；明显偏离可能是供电或降频策略变化。</p>" +
    "<p class='note'><b>注意</b>：电压是结果不是原因，排查时优先看频率、温度和功耗。</p>",
  "m-npu_hbm_clock_mhz.json":
    "<p><b>是什么</b>：HBM 工作频率（MHz）。</p>" +
    "<p><b>怎么看</b>：与 HBM 带宽利用率一起看；频率降低会直接压低可用带宽。</p>" +
    "<p class='note'><b>注意</b>：部分固件版本该项为固定值，属正常。</p>",
  "m-npu_hbm_ecc_single_bit_errors.json":
    "<p><b>是什么</b>：HBM 单比特 ECC 错误累计数。</p>" +
    "<p><b>怎么看</b>：偶发单比特可被 ECC 纠正，但持续增长说明内存颗粒在退化。</p>" +
    "<p class='note'><b>注意</b>：健康系统应长期为 0；非 0 且增长需要报修/换卡。</p>",
  "m-npu_hbm_ecc_double_bit_errors.json":
    "<p><b>是什么</b>：HBM 双比特 ECC 错误累计数。</p>" +
    "<p><b>怎么看</b>：双比特通常不可纠正，可能导致数据错误或进程异常。</p>" +
    "<p class='note'><b>注意</b>：任何非 0 都应视为严重告警。</p>",
  "m-npu_pcie_retry_total.json":
    "<p><b>是什么</b>：PCIe 重传累计次数。</p>" +
    "<p><b>怎么看</b>：持续增长说明链路质量差，可能拖慢 host 与 device 的数据搬运。</p>" +
    "<p class='note'><b>注意</b>：偶发少量重传可接受，关注增长速率。</p>",
  "m-npu_pcie_rx_errors_total.json":
    "<p><b>是什么</b>：PCIe 接收错误累计数。</p>" +
    "<p><b>怎么看</b>：与 retry 一起看，增长通常对应链路/硬件问题。</p>" +
    "<p class='note'><b>注意</b>：应长期为 0。</p>",
  "m-npu_health_error_count.json":
    "<p><b>是什么</b>：设备健康错误计数。</p>" +
    "<p><b>怎么看</b>：非 0 表示固件报告了健康异常，需要结合具体错误码定位。</p>" +
    "<p class='note'><b>注意</b>：这是聚合计数，不能只看总数，要看是否持续增长。</p>",
  "m-npu_utilization_ratio.json":
    "<p><b>是什么</b>：整卡综合利用率。</p>" +
    "<p><b>怎么看</b>：用于快速判断卡是否在忙；细分瓶颈仍要看 AICore / HBM / 带宽。</p>" +
    "<p class='note'><b>注意</b>：综合值可能掩盖内部单元的不均衡。</p>",
  "m-npu_aicore_clock_ratio.json":
    "<p><b>是什么</b>：AICore 当前频率相对最大频率的比例。</p>" +
    "<p><b>怎么看</b>：明显低于 1 且持续，说明在降频；配合温度/功耗判断原因。</p>" +
    "<p class='note'><b>注意</b>：轻载时也会降频省电，不一定是异常。</p>",

  /* ---------------- HCCS ---------------- */
  "h-npu_hccs_link_speed.json":
    "<p><b>是什么</b>：HCCS 卡间链路速率，8 张卡各一条线。</p>" +
    "<p><b>怎么看</b>：应稳定在链路标称值（本环境 224）；掉速说明链路降级或协商异常。</p>" +
    "<p class='note'><b>注意</b>：这是链路能力，不是当前吞吐；吞吐看 tx/rx bytes。</p>",
  "h-npu_hccs_tx_bytes_total.json":
    "<p><b>是什么</b>：HCCS 发送字节累计计数（按卡汇总全部 lane）。</p>" +
    "<p><b>怎么看</b>：曲线斜率代表发送速率；斜率突变对应通信密集阶段（如 AllReduce）。</p>" +
    "<p class='note'><b>注意</b>：是累计 counter，不是瞬时带宽；要看差分而不是绝对值。</p>",
  "h-npu_hccs_rx_bytes_total.json":
    "<p><b>是什么</b>：HCCS 接收字节累计计数。</p>" +
    "<p><b>怎么看</b>：与 tx 对照，收发应大致平衡；单侧明显偏低可能是链路或对端问题。</p>" +
    "<p class='note'><b>注意</b>：同样需要看斜率。</p>",
  "h-npu_hccs_retry_total.json":
    "<p><b>是什么</b>：HCCS 重传累计次数。</p>" +
    "<p><b>怎么看</b>：健康链路应长期为 0；增长说明链路不稳定，会拖慢集合通信。</p>" +
    "<p class='note'><b>注意</b>：非 0 持续增长需要排查光模块/线缆。</p>",
  "h-npu_hccs_error_total.json":
    "<p><b>是什么</b>：HCCS 错误累计次数。</p>" +
    "<p><b>怎么看</b>：应长期为 0；出现错误通常伴随通信超时或训练中断。</p>" +
    "<p class='note'><b>注意</b>：与 retry 一起看，error 更严重。</p>",
  "h-npu_hccs_healthy.json":
    "<p><b>是什么</b>：HCCS 链路健康状态（1=健康）。</p>" +
    "<p><b>怎么看</b>：全部为 1 表示链路正常；出现 0 要立即排查。</p>" +
    "<p class='note'><b>注意</b>：健康状态是快照，短暂抖动也可能被采到。</p>",

  /* ---------------- driver ---------------- */
  "d-ioctl.json":
    "<p><b>是什么</b>：驱动 ioctl 入口调用次数，按 handler 拆分（trs / devmm / hdcdrv 等）。</p>" +
    "<p><b>怎么看</b>：反映 host 与驱动交互的频度；某个 handler 异常高说明上层在频繁下发命令。</p>" +
    "<p class='note'><b>注意</b>：驱动层是整机聚合，当前 JSON 是 ~300 s 快照，不是时间曲线；不同 run 不能直接比绝对值。</p>",
  "d-hdc.json":
    "<p><b>是什么</b>：HDC 通道的 send / recv / submit / alloc 调用次数。</p>" +
    "<p><b>怎么看</b>：HDC 是 host 与 device 的消息通道，调用量突增通常对应通信或控制面繁忙。</p>" +
    "<p class='note'><b>注意</b>：同样是 ~300 s 快照，且为整机聚合。</p>",
  "d-task.json":
    "<p><b>是什么</b>：任务提交与门铃（doorbell）调用次数。</p>" +
    "<p><b>怎么看</b>：门铃次数反映任务下发频率；与 AICore 利用率对照，可判断是“下发少”还是“下发快但算得慢”。</p>" +
    "<p class='note'><b>注意</b>：门铃是异步提交，不代表任务已完成。</p>",
  "d-dma_iova.json":
    "<p><b>是什么</b>：DMA map/unmap 与 IOVA 分配/释放次数。</p>" +
    "<p><b>怎么看</b>：频繁 map/unmap 说明内存注册开销大，可能拖慢数据搬运。</p>" +
    "<p class='note'><b>注意</b>：快照值，整机聚合，不能分卡。</p>",
  "d-health.json":
    "<p><b>是什么</b>：驱动采集器自身的健康状态：BPF entry/exit 计数、更新错误、丢失计数。</p>" +
    "<p><b>怎么看</b>：`update_errors`、`count_drops`、`hist_drops` 应为 0；非 0 说明采集有丢事件，数据要打折看。</p>" +
    "<p class='note'><b>注意</b>：`missing_inflight` 是仍有未配对 entry 的数量，run 结束时少量残留正常。</p>",

  /* ---------------- process ---------------- */
  "p-proc_cpu_user_seconds.json":
    "<p><b>是什么</b>：目标进程用户态 CPU 累计时间（秒）。</p>" +
    "<p><b>怎么看</b>：斜率≈CPU 占用；突增说明该进程在忙。</p>" +
    "<p class='note'><b>注意</b>：是累计 counter，看差分。</p>",
  "p-proc_cpu_system_seconds.json":
    "<p><b>是什么</b>：目标进程内核态 CPU 累计时间（秒）。</p>" +
    "<p><b>怎么看</b>：system 时间高说明系统调用/驱动交互多，常见于大量 ioctl 或内存操作。</p>" +
    "<p class='note'><b>注意</b>：与 host span 对照，可判断开销在用户态还是内核态。</p>",
  "p-proc_rss_bytes.json":
    "<p><b>是什么</b>：进程常驻内存（RSS，MiB）。</p>" +
    "<p><b>怎么看</b>：稳态应平稳；持续上涨要排查泄漏或缓存膨胀。</p>" +
    "<p class='note'><b>注意</b>：RSS 含共享库，不等于独占内存。</p>",
  "p-proc_threads.json":
    "<p><b>是什么</b>：进程线程数。</p>" +
    "<p><b>怎么看</b>：线程数突增可能对应连接/请求堆积；突降可能是线程池回收或异常。</p>" +
    "<p class='note'><b>注意</b>：结合 qps 和运行队列看才有意义。</p>",
  "p-proc_fds.json":
    "<p><b>是什么</b>：进程打开的文件描述符数量。</p>" +
    "<p><b>怎么看</b>：持续上涨且接近上限，会导致 `too many open files`。</p>" +
    "<p class='note'><b>注意</b>：网络连接、文件、eventfd 都计入。</p>",
  "p-proc_sched_run_delay_seconds.json":
    "<p><b>是什么</b>：进程被唤醒后等待上 CPU 的时间（调度延迟）。</p>" +
    "<p><b>怎么看</b>：升高说明 CPU 争抢严重或 cgroup 限流，会直接放大请求延迟。</p>" +
    "<p class='note'><b>注意</b>：容器环境里受 CPU quota 影响明显。</p>",
  "p-proc_context_switches_voluntary_total.json":
    "<p><b>是什么</b>：自愿上下文切换累计次数（主动让出 CPU，如等锁/等 IO）。</p>" +
    "<p><b>怎么看</b>：快速增长说明进程经常阻塞等待。</p>" +
    "<p class='note'><b>注意</b>：与 off-CPU、futex 数据一起看。</p>",
  "p-proc_io_read_bytes.json":
    "<p><b>是什么</b>：进程读 IO 累计字节（GiB）。</p>" +
    "<p><b>怎么看</b>：斜率反映读取吞吐；模型加载、数据读取阶段会明显上升。</p>" +
    "<p class='note'><b>注意</b>：可能来自缓存，不一定是磁盘。</p>",
  "p-proc_io_write_bytes.json":
    "<p><b>是什么</b>：进程写 IO 累计字节（GiB）。</p>" +
    "<p><b>怎么看</b>：异常持续写入可能是日志刷盘或结果落盘。</p>" +
    "<p class='note'><b>注意</b>：结合磁盘 util 看是否成为瓶颈。</p>",

  /* ---------------- system ---------------- */
  "s-node_load1.json":
    "<p><b>是什么</b>：主机 1 分钟平均负载。</p>" +
    "<p><b>怎么看</b>：超过 CPU 核数说明有排队；与 runnable tasks、PSI 一起看。</p>" +
    "<p class='note'><b>注意</b>：load 包含不可中断睡眠任务，不能单独当 CPU 使用率。</p>",
  "s-node_load5.json":
    "<p><b>是什么</b>：主机 5 分钟平均负载。</p>" +
    "<p><b>怎么看</b>：用于看趋势，比 load1 平滑。</p>" +
    "<p class='note'><b>注意</b>：短时压测可能看不出变化。</p>",
  "s-node_cpu_seconds_total.json":
    "<p><b>是什么</b>：主机 CPU 累计时间（所有核汇总）。</p>" +
    "<p><b>怎么看</b>：斜率≈总体 CPU 使用；需结合核数换算成百分比。</p>" +
    "<p class='note'><b>注意</b>：累计 counter，看差分。</p>",
  "s-node_memory_mem_available_bytes.json":
    "<p><b>是什么</b>：主机可用内存（GiB）。</p>" +
    "<p><b>怎么看</b>：持续下降接近 0 会触发 swap/OOM；大模型服务通常保留较多 cache。</p>" +
    "<p class='note'><b>注意</b>：available 已扣除不可回收部分，比 free 更可信。</p>",
  "s-node_memory_mem_total_bytes.json":
    "<p><b>是什么</b>：主机总内存（GiB）。</p>" +
    "<p><b>怎么看</b>：用于计算使用率，通常是常数。</p>" +
    "<p class='note'><b>注意</b>：容器内看到的是宿主机内存，不是 cgroup 限额。</p>",
  "s-node_pressure_cpu_some_avg60.json":
    "<p><b>是什么</b>：CPU PSI（some）60 秒均值，表示至少有一个任务因 CPU 争抢而等待的时间占比。</p>" +
    "<p><b>怎么看</b>：大于 0 说明 CPU 有压力；持续升高会放大尾延迟。</p>" +
    "<p class='note'><b>注意</b>：PSI 比 load 更能反映真实排队。</p>",
  "s-node_pressure_io_some_avg60.json":
    "<p><b>是什么</b>：IO PSI（some）60 秒均值。</p>" +
    "<p><b>怎么看</b>：升高说明有任务在等 IO，可能是磁盘或网络存储瓶颈。</p>" +
    "<p class='note'><b>注意</b>：与磁盘读写、iowait 一起看。</p>",
  "s-node_pressure_memory_some_avg60.json":
    "<p><b>是什么</b>：内存 PSI（some）60 秒均值。</p>" +
    "<p><b>怎么看</b>：升高说明内存回收/缺页在拖慢任务，接近 OOM 前兆。</p>" +
    "<p class='note'><b>注意</b>：结合 available 和 swap 看。</p>",
  "s-node_runnable_tasks.json":
    "<p><b>是什么</b>：主机可运行任务数（运行队列长度）。</p>" +
    "<p><b>怎么看</b>：持续大于核数说明 CPU 排队。</p>" +
    "<p class='note'><b>注意</b>：瞬时抖动正常。</p>",
  "s-node_disk_read_bytes_total.json":
    "<p><b>是什么</b>：磁盘读取累计字节（GiB）。</p>" +
    "<p><b>怎么看</b>：斜率反映读吞吐；模型/数据加载阶段上升。</p>" +
    "<p class='note'><b>注意</b>：可能包含 page cache 命中。</p>",
  "s-node_disk_written_bytes_total.json":
    "<p><b>是什么</b>：磁盘写入累计字节（GiB）。</p>" +
    "<p><b>怎么看</b>：异常持续写入可能是日志或 checkpoint。</p>" +
    "<p class='note'><b>注意</b>：结合 IO PSI 判断是否影响业务。</p>",

  /* ---------------- Orinfer ---------------- */
  "o-orinfer_requests_running.json":
    "<p><b>是什么</b>：推理服务当前正在处理的请求数。</p>" +
    "<p><b>怎么看</b>：持续高位说明服务繁忙；与延迟、排队数一起看容量。</p>" +
    "<p class='note'><b>注意</b>：来自 Prometheus endpoint，不是 eBPF。</p>",
  "o-orinfer_requests_waiting.json":
    "<p><b>是什么</b>：排队等待处理的请求数。</p>" +
    "<p><b>怎么看</b>：持续大于 0 说明到达速率超过处理能力，是扩容信号。</p>" +
    "<p class='note'><b>注意</b>：短时排队正常，关注持续时间和峰值。</p>",
  "o-orinfer_compute_seconds_total.json":
    "<p><b>是什么</b>：推理计算累计时间（秒）。</p>" +
    "<p><b>怎么看</b>：斜率反映计算吞吐；与 token 数对照可估算每 token 成本。</p>" +
    "<p class='note'><b>注意</b>：累计 counter，看差分。</p>",
  "o-orinfer_generated_tokens_total.json":
    "<p><b>是什么</b>：累计生成 token 数。</p>" +
    "<p><b>怎么看</b>：斜率≈生成吞吐（tokens/s），是容量评估的核心指标。</p>" +
    "<p class='note'><b>注意</b>：与请求数一起算平均输出长度。</p>",
  "o-orinfer_prompt_tokens_total.json":
    "<p><b>是什么</b>：累计 prompt token 数。</p>" +
    "<p><b>怎么看</b>：反映输入规模；prompt 占比高时 prefill 压力大。</p>" +
    "<p class='note'><b>注意</b>：与 generated 比例可判断负载类型。</p>",
  "o-orinfer_admission_seconds_total.json":
    "<p><b>是什么</b>：请求准入（admission）累计耗时。</p>" +
    "<p><b>怎么看</b>：增长快说明调度/排队开销大，可能拖高首 token 延迟。</p>" +
    "<p class='note'><b>注意</b>：累计值，需看斜率。</p>"
};
