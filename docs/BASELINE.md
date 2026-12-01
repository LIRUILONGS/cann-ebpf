# 机器基线（baseline）

日期：2026-12-01
状态：`cann-ebpf baseline` 命令可用；文档结构以 `internal/baseline/schema.go` 为准。

## 1. 定位

`baseline` 回答**“这台机器是什么”**，`report` 回答**“这次跑出了什么”**：

| | baseline | report |
|---|---|---|
| 输入 | 本机 procfs/sysfs + 只读命令 | 一次 run 的 spans/metrics/stacks |
| 输出 | `cann.baseline.v1` 静态清单（JSON/MD/HTML） | 单次 run 的性能报告（HTML） |
| 时间语义 | 采集时刻的快照 | 覆盖 run 的整个时间窗 |
| 典型问题 | 几号卡、什么固件、几张网卡、HCCS 怎么连 | 哪个 kernel 慢、HCCL 有没有打满、尾巴多长 |

两者的交集很小：baseline 不做采样、不 attach eBPF、不产出时间线；report 不关心机器型号。
需要复现一次性能问题，通常是**两份基线 + 一份 report**：基线说明“机器没换”，report 说明“这次为什么慢”。

baseline 只读：只读 procfs/sysfs 和 `npu-smi`/`lspci`/`ethtool`/`dmidecode` 这类只读命令，不写任何系统状态。

## 2. 用法

```bash
# 1) 默认扫描：只写 JSON，脱敏开启
cann-ebpf baseline
# baseline out=baseline.json cards=8 unavailable=2 redacted=true bytes=15234

# 2) 带报告：同时出 JSON / Markdown / HTML，并允许 dmidecode 补 DIMM 详情
cann-ebpf baseline --out runs/host-a --format json,md,html --dmi
# baseline out=runs/host-a.json,runs/host-a.md,runs/host-a.html cards=8 unavailable=1 redacted=true bytes=61234

# 3) diff 两份基线：工具暂不内置 diff，用 jq 归一化后交给 diff
jq -S . host-a.json > /tmp/a.json
jq -S . host-b.json > /tmp/b.json
diff -u /tmp/a.json /tmp/b.json
# 只看关心的字段
jq '{cards: .npu.cards, driver: .npu.driver_version, toolkit: .cann.toolkit_version}' host-a.json
```

`jq -S` 先按 key 排序再比较，避免同一台机器因字段顺序不同产生噪声；`unavailable` 的差异要一起看，
否则“少了字段”会被误读成“硬件变了”。

参数：

| 参数 | 默认 | 说明 |
|---|---|---|
| `--out` | `baseline` | 输出路径基名，实际写 `<out>.<format>` |
| `--format` | `json` | 逗号列表 `json,md,html`；顺序即渲染顺序，重复项自动去重 |
| `--no-redact` | 关 | 输出原始序列号/MAC；默认脱敏 |
| `--dmi` | 关 | 允许调用 `dmidecode` 补 DIMM 详情，需要 root；失败只降级 |
| `--proc-root` | `/proc` | 覆盖 procfs 根，用于测试夹具、容器内挂载点或离线采集 |
| `--sys-root` | `/sys` | 覆盖 sysfs 根，用途同上 |
| `--timeout` | `5s` | 单条外部命令的超时，防止 `npu-smi` 卡住整个采集 |

结果只打印一行，格式固定：

```
baseline out=<已写出的文件，逗号分隔> cards=<发现的 NPU die 数> unavailable=<未采集项数> redacted=<true|false> bytes=<写出的总字节数>
```

一个文件都没写成功时 `out=<none>`。`cards` 数的是 `npu.cards` 的长度（die 数，不是整机卡数）；
`unavailable` 是 `unavailable` 数组长度，含义见第 5 节。

退出码与 `report` 一致：

| 退出码 | 含义 |
|---|---|
| 0 | 成功（所有请求的格式都已写出） |
| 2 | 参数错误（未知参数、空 `--out`、非正 `--timeout`、未知 `--format` 等） |
| 3 | 采集失败（`baseline.Collect` 返回错误；采集中途收到 SIGINT/SIGTERM 也走这里） |
| 4 | 写出失败：某个格式渲染或落盘失败，**其余格式继续写**，最后以 4 退出 |

SIGINT/SIGTERM 通过 `signal.NotifyContext` 传给采集器：正在跑的 `npu-smi` 等命令会被取消，
不写半成品文件。

## 3. 采集内容

顶层文档 `schema=cann.baseline.v1`，带 `generated_at`、`tool_version`、`unavailable`、`warnings`；
每个分区都带 `source`（或 `tool`）字段，说明值来自哪条路径或哪个工具。

| 分区 | 内容 | 来源 |
|---|---|---|
| `host` | hostname、OS 名/版本、kernel、arch、整机型号/主板/BIOS（DMI）、uptime、boot_time | `/proc/sys/kernel/*`、`/proc/uptime`、`/etc/os-release` |
| `cpu` | model、vendor、sockets/cores/threads、max/min/cur 频率、`cache_kb`、NUMA 节点 | `/proc/cpuinfo`、`/sys/devices/system/cpu/*`、`/sys/devices/system/node/*` |
| `memory` | total/free/available/swap；DIMM 的 locator/size/type/speed/rank/serial | `/proc/meminfo`；DIMM 需 `dmidecode`（`--dmi`） |
| `pci` | slot、vendor_id、device_id、class、driver、link_speed/width、numa_node、is_npu/is_net/is_storage | `/sys/bus/pci/devices` |
| `net` | name、mac、driver、speed、duplex、mtu、oper_state、numa_node、pci_slot、RDMA 设备 | `/sys/class/net`、`/sys/class/infiniband`、`ethtool`（可选） |
| `disk` | name、model、size_gb、rotational、挂载点 | `/sys/block`、`/proc/mounts` |
| `npu` | available、tool、驱动版本；每 die 的 index/name/health/bus_id/board_id/firmware/hbm_total_mb/chip_count/numa_node；HCCS 拓扑矩阵 | `npu-smi info`、`npu-smi info -t hccs` |
| `cann` | toolkit/driver/firmware 版本、ascend_home、version_file | CANN 安装目录中的版本文件（路径记录在 `version_file`） |

裁剪后的示例：

```json
{"schema":"cann.baseline.v1","generated_at":"2026-12-01T02:00:00Z","tool_version":"0.7.0",
 "host":{"hostname":"node-01","kernel":"5.10.0-136","arch":"arm64","system_model":"AT900 A2 RCKc"},
 "npu":{"available":true,"tool":"npu-smi","driver_version":"23.0.3","cards":[
   {"index":0,"name":"910B2","health":"OK","bus_id":"0000:C1:00.0","hbm_total_mb":65536,"chip_count":1}],
   "topology":{"available":true,"card_count":8,"peer":[["-","HCCS",...]],"link_speed":[392,392,...]}},
 "memory":{"total_kb":1056964608,"dimms":[{"locator":"DIMM000","size_mb":65536,"type":"DDR4","serial":"****1A2B"}]},
 "unavailable":[{"section":"disk","field":"sda.model","reason":"sysfs 未暴露 model，且未安装 smartctl"}]}
```

## 4. 脱敏

默认对能唯一定位**单台物理机器**的字段打码；schema 后续若增加 UUID 类字段，沿用同一规则。

| 字段 | 规则 |
|---|---|
| DIMM `serial` | 保留末 4 位，其余替换为 `****`，例如 `****1A2B`；不足 4 位整体打码 |
| 网卡 `mac` | 前三段打码，保留后三段，例如 `**:**:**:c0:ff:ee` |

`--no-redact` 关闭脱敏、输出原文，只在确需资产核对时使用。

为什么默认脱敏：

- 基线经常被贴进工单、聊天群、PR 和 CI artifact，序列号和 MAC 足以把一份文档关联到具体机器、机架甚至采购批次；
- 泄露的成本远高于收益：脱敏后仍能区分“两块不同的盘/两张不同的卡”，也保留末几位用于对机箱标签；
- 机型、驱动版本、拓扑这些**真正用来比较**的信息完全不受影响，`diff` 的结论不变。

## 5. 不可用项

**采集不到就写原因，不填默认值。** 这是本工具最重要的一条规则：

- 缺失的字段用 `omitempty` 省略，而不是写 `0`、`unknown` 或空字符串；
- 每一项缺失在顶层 `unavailable` 里留一条 `{section, field, reason}`，`reason` 必须说清“缺什么、为什么缺”；
- `field` 为空表示**整块**没采到（例如容器里没有 `dmidecode`，整块 `memory.dimms` 缺失）；
  有 `field` 表示只有单个字段缺失。

**`unavailable` 不等于 0。** `0` 是有效测量值：HBM 使用 0MB、链路速率 0、swap 0KB 都是真实状态；
而 `unavailable` 表示“不知道”。把两者混在一起会得出错误结论——例如把“没装 `npu-smi`”读成“没有 NPU”，
或把“没有权限读 DIMM”读成“内存条没插”。

常见原因：

| 现象 | 原因 |
|---|---|
| `memory.dimms` 整块缺失 | 未加 `--dmi`、非 root，或容器内 `/dev/mem` 不可见 |
| `npu.available=false` | 未安装 `npu-smi`、非 Ascend 机器，或命令超时/权限不足 |
| `disk.*.model` 缺失 | 虚拟盘或 sysfs 未暴露 model |
| 虚拟化环境下 pci/net 字段大面积为空 | 虚拟机没有透传对应设备 |

`unavailable` 的条数随权限和环境变化，**不能当成机器健康分**；同一台机器用 root 采和用普通用户采，
条数会不同，比较基线时要先对齐采集方式。

`warnings` 与 `unavailable` 分开：`unavailable` 是“没采到”，`warnings` 是“采到了但可能不准”
（解析降级、命令返回非零但有部分输出等）。

## 6. 报告

HTML 为**单文件离线**，无外部 JS/CSS，含一张**整机拓扑图**：

- 每个 NUMA 节点一个面板（4 列网格），面板内标注该节点的 CPU 区间与内存容量；
- 面板内列出**归属该 NUMA 的 NPU 卡与物理网卡**（NPU 蓝、RDMA 网卡橙、普通网卡灰）；
- 卡与卡之间画 **HCCS 连线**（颜色区分 HCCS / SIO，虚线表示 npu-smi 报告无链路）；
- 因此一眼能看出「哪张卡挂在哪个 NUMA、和谁互联、网卡是不是同域」。

Markdown 版对应给出 **NUMA 归属表**（NUMA | CPU | 内存 | NPU | 网卡），便于粘贴到工单。


三种格式由同一份 JSON 渲染，内容一致，按用途选：

| 格式 | 用途 |
|---|---|
| `json` | 权威格式，机器可读；入库、打标签、跨机器 diff 都以它为准 |
| `md` | 纯文本，适合粘进 issue、PR、工单，或放进代码仓库的 `docs/` |
| `html` | 单文件离线报告，适合存档、交付和现场演示 |

HTML 版特点：

- **单文件**：CSS/JS 内联，无外部 CDN、无网络请求，拷到没有外网的机器上双击即可打开；
- 含 **NPU/HCCS 拓扑图**：按 `npu.topology.peer` 的链路矩阵画卡间连接，一眼看出哪几张卡之间没有 HCCS 通路；
- 不可用项和 warning 在报告里显式标出，不会和“值为 0”混淆；
- 默认脱敏后的值直接呈现在报告里，交付给外部前无需二次处理（需要原文时再加 `--no-redact`）。

## 7. 依赖

- **静态二进制**：标准库实现，无第三方 Go 依赖，`CGO_ENABLED=0` 构建，可直接拷贝到目标机；
- **基线能力不依赖外部命令**：host/cpu/memory/pci/net/disk 的主要信息来自 procfs/sysfs；
- 外部命令全部**可选**，缺失只降级，不影响其他分区：

| 命令 | 提供什么 | 缺失时 |
|---|---|---|
| `npu-smi` | NPU 卡片信息、驱动版本、HCCS 拓扑 | `npu.available=false` + reason，其余分区照常 |
| `lspci` | PCI 设备的可读名称 | 用 sysfs 的 vendor/device id 兜底 |
| `ethtool` | 网卡速率、双工 | 只保留 sysfs 能给的字段 |
| `dmidecode` | DIMM 型号/序列号/速率 | 整块 `memory.dimms` 记为 unavailable |

- `--timeout`（默认 5s）作用于每条外部命令，避免某个工具挂住整次采集；
- 容器内只要有可读的 `/proc` 与 `/sys` 就能跑，`--dmi` 在容器内通常不可用（见第 8 节）。

## 8. 边界

- **不读驱动私有结构**：不 open `/dev/davinci*`、不 ioctl、不解析 CANN 动态库内部；
  只看公开的 procfs/sysfs 和只读命令输出，因此不会干扰在跑的训练/推理任务。
- **不推断卡间物理链路**：HCCS 拓扑是照抄 `npu-smi` 的链路表，工具不猜线缆走向、不猜交换机、
  不推断跨框连接；没有链路信息时就是 unavailable，而不是画成“全互联”。
- **容器内 `dmidecode` 不可用**：SMBIOS 通常不可见，`--dmi` 会失败并降级，DIMM 序列号缺失属预期，
  需要完整 DIMM 信息时请在宿主机上采集。
- **静态快照**：baseline 不代表负载、利用率、温度或健康趋势；这些看 metrics/hardware 与 report。
- **跨机器 diff 需要人工判断**：不同内核、固件、虚拟化平台会导致字段天然不同，
  先看 `unavailable` 再看 diff。
- **不内置 diff/入库**：比较用 `jq`/`diff` 或外部资产系统，工具只负责产出一份可比较的文档。

## 9. 真机验证（2026-12-01，<TARGET_HOST>）

在 8×910B2（npu-smi 25.2.1）上实跑 `cann-ebpf baseline --format json,md,html --dmi`，
用来校正"照文档猜格式"与实际输出的差异。结论：**不可用项从 5 项降到 2 项**，且这 2 项都是真的没有。

| 字段 | 实测值 |
|---|---|
| 整机型号 | `HUAKUN AT900 A2 RCKc`（来自 DMI，arm64 的 cpuinfo 没有型号字段） |
| 主板 / BIOS | `IT21SK4C` / `7.09` |
| CPU | `HiSilicon implementer 0x48 part 0xd01 variant 0x1`，4 socket / 192 core / 192 thread |
| L1d/L1i/L2/L3 | 64 / 64 / 512 / 24576 KB |
| NPU | 8 张 910B2，Health `OK`，Bus `0000:C1:00.0` 等，固件 `7.7.0.9.220`，Board `0x31` |
| HBM | 每卡 `约 60.9 GB / 64 GB`（used/total） |
| NUMA | 0 / 2 / 4 / 6 四组，每卡一张，卡 1、3 在 node 0 |
| HCCS | 8×8 全互联，28 条 `HCCS` 链路，0 条 `NA` |
| 驱动 / 固件版本 | `25.2.1` / `7.7.0.9.220`（来自 `/usr/local/Ascend/{driver,firmware}/version.info`） |
| 剩余不可用 | `cpu/freq`（该 arm64 机器无 `cpufreq`）、`cann/toolkit_version`（宿主只有驱动，无 CANN toolkit） |

### 这次实测修掉的四个坑

1. **`/sys/bus/pci/devices/<slot>` 是符号链接**：`entry.IsDir()` 对符号链接为 false，
   用它过滤会让 NUMA 映射表在所有真机上恒为空，而 fixture（真实目录）反而通过。
2. **NUMA node 0 不能当"未知"**：`numa_node` 用 `omitempty` 会把合法的 0 吞掉，
   已改成 `*int`（nil=未知，0=node 0）。
3. **arm64 无 `model name`/`physical id`/`core id`**：核数改从 `sysfs topology` 统计，
   型号用 `CPU implementer/part` 生成事实性标识，整机型号走 DMI。

### 另一个易漏点

`npu-smi info -t board` **没有** Health 和 HBM 容量，这两项只在 `npu-smi info` 主表里；
`*_latency_ns` 之类的直方图同理需要单独处理。解析器已合并两条输出。
