# cann-ebpf 实习生项目 · 入职评估报告

> 评估对象：`C:\Users\liruilong\pentagi\cann-ebpf`（GitHub: `LIRUILONGS/cann-ebpf`）
> 评估方式：全量源码/文档/构建/测试/CI/仓库卫生审查 + 可复现实验验证
> 评估立场：**从严、就事论事、以"能否低成本接手生产"为标准**（人力成本高于代码成本）
> 结论时点：2026-12-02

---

## 0. 一句话结论

**这是一个"领域深度与产出速度显著高于工程规范度"的项目：技术判断力接近中级偏上，交付纪律与安全合规意识偏初级。** 代码不是玩具，真实跑过 8×910B2、有 62K 行 Go + 13K 行文档 + 68 图报告；但仓库卫生、持久化/中断语义、CI 质量门、以及**把客户生产环境信息发布到公网**这几项，暴露了"能做出东西"与"能负责一个生产系统"之间的差距。**建议按 P5/中级录用 + 3 个月重点考核（安全合规、生产加固），不给高级；若岗位是预研/原型可给强 Hire。**

---

## 1. 项目事实画像（先摆事实）

| 维度 | 实测数据 |
|---|---|
| 语言/规模 | Go 62,155 行 / 270 个 `.go`；C(BPF) 4 个探针程序 |
| 测试 | **117 个 `_test.go`**；`go test ./...` 除 1 个环境相关用例外全绿 |
| 覆盖率（实测） | preflight 91.9%、diagnose 87.0%、baseline 87.7%、analyze 86.5%、stacks 85.0%、metrics 80.7%、report 80.5%、runlog 77.3%、analytics 77.8%、probes 55.6%、discovery 49.5%、elfutil 16.9%、tracefs 8.8%、cmd 24.1% |
| 文档 | `docs/` 约 **85 篇 Markdown / 13,139 行** + 数据/图片/演示报告 |
| 提交 | 189 commits / 8 天（11-25 → 12-02），172 次人工作者 + 17 次 `cann-ebpf` 身份 + 1 bot；平均 7.4 文件/commit，约定式提交 |
| 子命令 | `main.go` 实际 18 个（+version=19），README 写"共 14 个" |
| 交付形态 | 单文件离线 HTML 报告（约 8–9MB，内嵌 ECharts）、Prometheus `/metrics`、JSONL+manifest |
| 真实环境 | 8×Ascend 910B2、CANN 9.0.1/9.2.0、openEuler 5.10 aarch64；README 与 docs 有真实 run 证据 |

> 备注：8 天 62K 行 + 13K 行文档、且出现 `cann-ebpf` 机器人提交身份与"generated command reference"，**高度疑似大量使用 AI 生成/代理**。这不是缺点本身，但意味着**必须通过面试验证其对代码的真实掌控度**（见第 6 节追问清单），不能仅凭仓库质量推断个人能力。

---

## 2. 优点（必须如实承认，且明显高于一般实习生）

### 2.1 数据完整性/可溯源设计，超出新手水平
- `internal/runlog/writer.go` 全量互斥、fail-fast（一旦写失败进入 `failed` 态并拒绝后续写）、`Flush()` 先 `fsync` 再推进 `manifest.event_count`、关闭时对 JSONL 做 SHA256 并写入 `segments`、`errors.Join` 聚合关闭错误、`Seq` 严格单调校验。这套"证据可校验"的思想不是背出来的。
- `render.go:23` 把 JSON 负载里的 `</` 转义为 `<\/`，`__TITLE__` 走 `html.EscapeString`——**主动防了 `<script>` 注入与 HTML 注入**，说明作者想过安全边界。

### 2.2 eBPF 内核侧细节扎实
- `cann.bpf.c` 用 `sched_switch` 的 `prev_pid@24 / next_pid@56`、`sys_enter_futex` 的 `op@24` 等**固定偏移**，并在注释里说明这是按 5.10 aarch64 tracepoint 格式核对过的；futex 明确改用 syscall tracepoint 而非 kprobe，理由（内核可能 inline/clone `futex_wait`）写得很专业。
- `blocking_enter/exit` 用 `inflight` 深度计数防嵌套重复计时，`BLOCKING_MAX_DEPTH` 兜底 uretprobe 丢失，`sched_process_exit` 清理 tid 复用——这些都是**踩过坑才会写的代码**。
- `aclrtMemcpyAsync` 的 `x3=count / x4=kind` 按 arm64 ABI 取参并注明"verifed against disassembly"，没有瞎猜 size。

### 2.3 分层降级与故障隔离
- `probes/loader.go`：主 uprobe 采集与可选 blocking 程序**分两次加载**，blocking 的 verifier 不兼容绝不会拖垮主 span 路径；`MapReplacements` 复用 `tid_state` 避免重复建 map。
- 各数据源"不可用 → WARN 而非 abort"（DCMI 缺失、硬件源缺失等），保证一次采集不会因单源失败而全废。

### 2.4 运维素养（这是最超预期的地方）
- `deploy/install.sh`、`experiments/profiler-patch/apply.sh`：**默认 dry-run**、SHA256 校验、时间戳备份、`bash -n` 语法校验、原子替换、配套 `rollback.sh`、`.applied` 标记。这是生产运维脚本的标准姿势，很多工作三年的人都做不到。
- manifest 记录 host/kernel/CANN 版本、PID、库文件哈希、artifact 哈希，可复现。

### 2.5 基础代码卫生在线
- `gofmt -l` **零告警**；`go vet ./...` **零告警**；`panic(` **0 处**；`internal/` 层**不直接 `fmt.Print`**（输出统一在 cmd 层）；`-race` 在 runlog/analytics/device/export 上**全绿**；提交信息规范、粒度合理。

### 2.6 文档中的定量分析能力很强
- `docs/CAPACITY-MODEL.md` 对真实服务日志做容量建模：显式列假设 A1–A6、给区间估计（而非拍脑袋点估计）、给**证伪判据**、标注【实测】/【估算】、甚至指出"与既有文档口径差 7.8pp 来自分子覆盖 393 条不一致"。这种"可被审计的分析"是稀缺能力。

---

## 3. 缺点（按严重度分级；每条附证据与影响）

### P0 — 阻断级（不修不能上生产）

**P0-1　`attach` 无信号处理，Ctrl-C 即丢数据 + manifest 永远停在 running。**
- 证据：`cmd/cann-ebpf/sample.go:92`、`stacks.go:146`、`baseline.go:168` 都用了 `signal.NotifyContext`，唯独旗舰命令 `attach.go` **0 处** `signal`（`attach.go:196` 只有 `context.WithTimeout`）。
- 影响：Go 对 SIGINT 的默认动作是**直接退出、不执行 defer**。10 分钟采集在第 8 分钟被 Ctrl-C：`writer.CloseWithError` 不执行 → `manifest.json` 停在 `status=running`、`event_count=0`、无 `segments` 哈希、无 `summary.json`；同时 bufio 里未落盘的尾部 span 丢失。对一个"观测工具"而言，这等于**最需要它的时候它留下半截证据**。
- 修复：`attach` 改用 `signal.NotifyContext(SIGINT,SIGTERM)`，把信号翻译成"提前停止采集"（复用 `runCtx.Done()` 分支），保证走完整 teardown。

**P0-2　`runlog.Writer.Flush()` 在整个采集期从不被调用——持久化语义与 metrics/hardware 不一致。**
- 证据：`internal/probes/*.go` 对 `writer.Flush` 的调用数为 **0**；`run.go:400` 的 `reader.Flush()` 是 ringbuf reader，不是 writer。而 `internal/metrics/collector.go:304/314`、`internal/hardware/collector.go:198/222` **都会周期性 flush 各自的 writer**。
- 影响：`writer.go:215` 注释明确写着"Flush makes all accepted spans durable before advancing manifest event_count"，但这个 API 在 attach 路径成了**死代码**。后果：运行中 `manifest.event_count` 恒为 0（监控/自动化读不到进度）、无中途 fsync（崩溃丢尾部）、与 metrics/hardware 的耐久性策略自相矛盾。
- 修复：`consumeRing` 里按时间/条数节流调用 `writer.Flush()`（例如每 5s 或每 N 条），或起独立 flusher goroutine。

**P0-3　`experiments/` 子模块带 BOM，整个模块无法编译/测试，3.6K 行是死代码，且被根 `./...` 静默排除。**
- 证据：`experiments/go.mod` 首字节 `EF BB BF`（UTF-8 BOM），`go build/vet/test` 全部报 `unexpected input character '\ufeff'`；根 `go list ./...` 只返回 25 个包，**不含 experiments**（嵌套 module 被跳过）。
- 影响：`experiments/report-views`（11 个 `.go` + 6 个 `_test.go`，`package report` 却依赖 `cann-ebpf/internal/report`，跨 module 根本 import 不了 internal）既不编译也不测试，读者会被误导以为它是活的实验代码。这是典型的"以为删了其实没删干净"。
- 修复：要么彻底删除 `experiments/report-views`（生产已不需要），要么并入主 module 并加 `//go:build experiment`；`experiments/go.mod` 去掉 BOM。

**P0-4　公开仓库 + 公开 Pages 站点泄露真实生产环境信息与客户数据（合规红线）。**
- 证据（已联网核实）：`https://github.com/LIRUILONGS/cann-ebpf` 返回 **HTTP 200（公开）**；`https://liruilongs.github.io/cann-ebpf/CAPACITY-MODEL.md` 返回 **HTTP 200**，正文含 `root@<TARGET_IP>`、主机名 `<TARGET_HOST>`、容器名 `<WORKLOAD_CONTAINER>`、内核指纹 `5.10.0-136.108.0.188...`、`ssh root@... docker exec ...` 命令、23.8MB 生产日志统计、真实 token/时延数据。`docs/` 下同类文件还有 `DRIVER-METRICS.md`、`HANDOFF.md`、`LIVE-RUNS-20261128.md`、`VERIFICATION-20261128.md` 等。
- 影响：公网可检索到客户/内网 IP、主机名、root SSH 调用方式与生产遥测数据。对一家公司而言这是**数据外泄 + 供应链安全问题**，不是代码风格问题。
- 修复（**立即**）：仓库转私有或迁出这批文档；`docs/` 拆分 `public/`（USER/COMMANDS/ARCHITECTURE）与 `internal/`（不进 Pages）；对 IP/主机名/容器名/路径做脱敏；轮换任何暴露过的凭据（本次未发现明文密码，但 SSH 目标与主机指纹已暴露）。**这是本报告第一优先级。**

**P0-5　按 README 的安装步骤装完，`orinfer`/`vllm-ascend` profile 直接加载失败（已复现）。**
- 证据：profile 用 `extends: ../configs/ascend-host.yaml`，解析逻辑在 `internal/config/load.go:181` `filepath.Join(filepath.Dir(abs), extends)`；而 `deploy/install.sh` 只 `install configs/base.yaml`，**不装 `configs/ascend-host.yaml`**（README 的手动步骤 `cp profiles/*.yaml` 也不带 configs）。我按此布局实测：`validate --config profiles/orinfer.yaml` → `open .../configs/ascend-host.yaml: The system cannot find the file specified`，exit=2。
- 影响：文档承诺"装到 /usr/local/bin 后任意目录都能跑 `pids --profile orinfer`"，实际装完两个主 profile 全废。
- 修复：`install.sh` 安装整个 `configs/`；`extends` 支持搜索路径（`--profiles-dir` 同级 configs），或在 profile 内联必要字段。

### P1 — 高优（影响可维护性/自动化可信度）

**P1-1　报告模板是 1.2MB 单体 HTML，内嵌 1.03MB ECharts + ~1768 个函数，无构建、无 lint、无测试；模板顶部注释仍是复制残留。**
- 证据：`internal/report/template.html` 1,202,780 字节，最大内联 script 1,030,371 字符；开头 `/* cann-ebpf — GitHub Pages landing site */`（明显从落地页拷来未改名）。`render.go` 用 `strings.ReplaceAll` 拼装。
- 影响：模板即"不可测的黑盒"；改一个图表要动 1.2MB 文件；`__DATA__` 全量替换意味着任何新增字段都进同一 JSON；PDF/Markdown/HTML 三套渲染逻辑（`pdf.go`、`markdown.go`、`report.go`）容易各说各话。

**P1-2　错误/退出码语义混乱，采集失败可能返回 0。**
- 证据：`probes/run.go:499` 显式 `return result, nil`，即使 `runErr != nil`（只在 warnings 里记一行，`run.go:466-467`）；`cmdAttach` 用 2/3/4/5/6 表示不同失败但**无任何文档**（`usage()` 只有一行）；`writeJSON` 忽略 `json.MarshalIndent` 错误且无返回值。
- 影响：自动化脚本无法据退出码判断"这次采集是否可信"；CI/Pipeline 会把带告警的失败当成功。

**P1-3　版本溯源漂移：manifest 记录的 tool_version 与二进制版本不一致。**
- 证据：`main.go:20` `toolVersion = "0.7.0"`；`internal/probes/api.go:15` `DefaultToolVersion = "0.6.0-m2"`；`cmdAttach` 构造 `probes.Options` 时**未传 `ToolVersion`**（`attach.go:198-224`），`normalize()` 落到默认值 → 每个 run 的 `manifest.json` 都写 `0.6.0-m2`。
- 影响：证据链版本号造假，事后无法确定某份报告由哪个二进制生成。

**P1-4　巨型函数，测试与维护成本高。**
- 证据（括号深度启发式，实测）：`probes.Run` 472 行、`BuildSummary` 278、`renderTopologySVG` 262、`report.LoadMetrics` 236、`cmdReport` 230、`metrics.Collector.Run` 229。`cmdAttach` 287 行、**30 个 flag**。
- 影响：单测只能覆盖片段；改一处要重读数百行。

**P1-5　BPF 平台绑定全硬编码，无 CO-RE，内核/ABI 一变即失效。**
- 证据：`cann.bpf.c` 用 legacy `struct bpf_map_def`（非 BTF `.maps`）、手写 `arm64_user_regs`、硬编码 tracepoint 偏移。无 libbpf CO-RE、无 BTF。
- 影响：对 5.10 aarch64 之外的任何内核（升级、x86 开发机、6.x）都不保证可用，且失败会以 verifier 报错形式出现，排查成本高。项目自称只支持该环境，可接受，但应在 README 显式标注"非 CO-RE，仅限已验证内核"。

**P1-6　预编译 `.bpf.o` 直接入库、无 Makefile/构建脚本、CI 不校验。**
- 证据：`internal/{probes,metrics,stacks}/bpf/*.bpf.o` 共 ~0.98MB 二进制入库；`cann.bpf.c` 头部注释给了 clang 命令但**没有 Makefile**；`.github/workflows/release.yml` 只 `go build`，不重建/比对 `.o`。
- 影响：`.c` 与 `.o` 可能不同步（改源码忘重编），且二进制产物不可审计/不可复现。

**P1-7　CI 质量门缺失。**
- 证据：`.github/workflows/` 仅 `pages.yml`（发布 docs）与 `release.yml`（tag 时 test+build）。**没有** `go vet`、`gofmt`、`-race`、`govulncheck`、`golangci-lint`；仓库**无任何 lint 配置**。
- 影响：上面 P0-3 的 BOM、P1-3 的版本漂移、P1-2 的吞错，本可由 lint/CI 自动拦住。

**P1-8　无 LICENSE。**
- 证据：根目录无 `LICENSE`/`COPYING`。公开仓库 + 公开 Pages → 法律上默认"保留所有权利"，对外使用/二次分发无授权依据。

### P2 — 中低优（整洁度/一致性）

- **P2-1 仓库卫生差**：工作区 `.analysis/` **7.36GB**（一份误入的 Chrome 用户配置，含 Crashpad、扩展缓存），根目录还有畸形 `C:` 目录（Windows 路径转义 bug 的产物，`git ls-files` 未跟踪，但在工作区），加上 17MB `cann-ebpf.exe`、`dist/`、`runs/`。虽多被 `.gitignore`/未跟踪，但**把项目打包/交接时会一并带走 7.4GB 垃圾**。
- **P2-2 文档 sprawl**：85 篇、13,139 行，M0–M5 / B1–B4 / A3–A8 的"计划/验证/交接/修复清单"混杂，`PLAN.md` 49KB、`REPORT-QUALITY-FIXLIST.md` 54KB、`HANDOFF.md` 43KB。用户文档（USER/COMMANDS/ARCHITECTURE）反被淹没；大量点对点证据（`*-20261128`）注定很快过期。
- **P2-3 README 与实际不符**：说"共 14 个子命令"（实 19）；架构图说"37 个 CANN 函数"，`functions.go` 实为 **46**，实测某次 run 启用"15 个"——三处口径不一。
- **P2-4 空转/吞错**：约 68 处 `_ =`（部分合理如 Close，但混杂关键错误）；`truncate()` 用 `s[:n]` 按字节截断，会切坏 UTF-8 中文（`main.go` 尾部）。
- **P2-5 `kernel-symbols.yaml` 放在 `profiles/`**，被 `LoadAllProfiles` 当 Profile 解析失败，每次 `discover`/`pids` 都产出一条噪音 WARNING（`discovery/profiles.go:88-91` 警告后 continue，不致命但脏）。
- **P2-6 环境耦合测试**：`report.TestRenderChartImagesEndToEnd` 会真的拉起 Chrome，在受限环境（本沙箱）**直接 FAIL 整套测试**（`images_test.go:210-215`）。虽然无浏览器时会 Skip、且已带 `--no-sandbox`，但"单元测试依赖真实浏览器"应放 `//go:build integration` 或 env 开关（可视为集成测试）。
- **P2-7 内存放大**：`report.Build` 对 `in.Spans` 整份复制（`report.go:343` `make(...len(in.Spans))`），10 分钟 42 万 span 时峰值内存 2–3×；可接受但不必要。
- **P2-8 BPF 小隐患**：`on_exit` 在 `bpf_map_delete_elem` 之后才读 `value->size`（`cann.bpf.c:378/421`），RCU 下实际安全但属于"依赖实现细节"；`blocking_exit` 仅在 `cfg->enabled` 时排水，运行中关闭探针会使该 tid 深度泄漏（有 `BLOCKING_MAX_DEPTH` 兜底）。

---

## 4. 优化方案（按优先级 + 验收标准 + 粗估工时）

> 原则：先堵合规与正确性，再谈架构；能用 CI 自动拦的绝不靠人记。

### 第 0 阶段：合规止损（1 天内，最高优先）
1. 立即将仓库设为 private，或把 `docs/` 中带内网信息的文档移出 Pages；`gh-pages` 分支历史亦需清理。
2. 对 `<TARGET_IP>`、`<TARGET_HOST>`、`<WORKLOAD_CONTAINER>`、内核指纹、`ssh root@` 命令做脱敏/移除。
3. 评估暴露面：确认无明文凭据（本次未检出 password/token），但重置任何曾在此机使用过的密钥。
- **验收**：公网 `CAPACITY-MODEL.md` 返回 404；`grep -rE '\d+\.\d+\.\d+\.\d+' docs/` 无真实 IP。

### 第 1 阶段：正确性修复（约 3–5 人日）
4. `attach` 接 `signal.NotifyContext`，信号→优雅停止→完整 teardown（P0-1）。
5. `consumeRing` 周期性 `writer.Flush()`（5s 或 5k 条）（P0-2）。
6. **删除** `experiments/report-views` 与 `experiments/go.mod`（或修 BOM + 并入主 module）（P0-3）。
7. `install.sh` 安装整个 `configs/`；`extends` 增加搜索路径（P0-5）。
8. `probes.Options` 显式传 `ToolVersion`，或让 `cmd` 统一注入单版本常量（P1-3）。
- **验收**：新脚本 `go test` 后 `kill -INT` 一次，`manifest.json` 为 `status=done` 且 `segments` 有哈希；`experiments` 不再出现在仓库；按 install.sh 全新安装后 `pids --profile orinfer` 成功。

### 第 2 阶段：质量门与可复现（约 1–2 周）
9. 加 CI：`gofmt -l`、`go vet`、`go test -race ./...`、`govulncheck`、`golangci-lint`（先只开 errcheck/ineffassign/staticcheck 核心集）。
10. 加 Makefile：`bpf`（clang 重建 `.bpf.o`）、`test`、`build`；CI 里重建并比对 `.o`，禁止 `.o` 与 `.c` 漂移。
11. 补 `LICENSE`（内部项目至少写"Proprietary / Internal Use Only"）。
12. 把 `TestRenderChartImages*` 挪到 `//go:build integration`。
- **验收**：PR 不带 `gofmt`/lint 通过不能合并；`make bpf && git diff --exit-code` 通过。

### 第 3 阶段：架构与可维护（约 3–4 周，可按需）
13. 报告模板拆分：`template.html` 拆为 `_layout.html + charts/*.js + echarts.min.js`，用 `go:embed` + 简单拼接/`html/template` 组装；把内联 JS 纳入 lint/单测（至少用 node 跑一遍无语法错误）。目标：模板主文件 < 100KB。
14. 拆巨型函数：`probes.Run` 按"加载→采集→排空→封存"拆成 4–5 个 < 100 行函数；`cmdAttach` 的 30 个 flag 收敛为 `attachConfig` 结构体 + 分组构造。
15. 统一退出码规范并写入 `--help`：0 成功、2 用法、3 无目标、4 IO、5 采集失败、6 报告失败；**采集失败必须非 0**（P1-2）。
16. 文档重构：`docs/` 分 `guide/`（用户）与 `internals/`（过程记录，不进 Pages），点对点证据归档到 `docs/internals/archive/`。
17. 内存：报告改为流式/单遍聚合，去掉 `in.Spans` 整份复制；大 JSON 用 `json.Decoder` 逐条。
- **验收**：模板 < 100KB 主文件；无函数 > 150 行（可加 `funlen` lint）；报告 42 万 span 峰值 RSS 下降 ≥40%。

### 第 4 阶段：稳健性（长期）
18. BPF 迁移到 BTF + CO-RE（`SEC(".maps")` + `vmlinux.h`），至少让 tracepoint 偏移不写死；README 明确"当前仅验证 5.10 aarch64"。
19. `on_exit` 先取 `size/kind` 再 delete；`blocking_exit` 无条件排水。
20. 增加"端到端伪 run"回放测试：用仓库内 `testdata` 跑 `report`/`diagnose` 断言关键数字，替代对真实硬件的依赖。

---

## 5. 人力成本视角：值不值得留、怎么用

| 维度 | 评价 | 说明 |
|---|---|---|
| 领域理解（eBPF/CANN/NPU 观测） | **强** | 内核探针、ABI、tracepoint 偏移、CPython offsets 都吃透了 |
| 产出速度 | **极强** | 8 天 62K 行 + 大量真实验证；疑似 AI 协作，需面试验证深度 |
| 工程质量 | **中** | 测试与格式好，但持久化语义、错误语义、CI 门、死代码管理弱 |
| 架构能力 | **中** | 包划分合理（18 个 internal 包），但巨型函数、1.2MB 模板、三套渲染并存 |
| 安全/合规意识 | **弱（关键短板）** | 把生产 IP/主机名/root 命令/遥测发布公网；无 LICENSE |
| 可维护性意识 | **中偏弱** | 文档海量但无分层；死模块、BOM、陈旧 exe、7GB 垃圾留在工作区 |

**结论建议**：
- **级别**：P5 / 中级偏下（按能力给到中级上限，但**不给高级**——高级的门槛是"能对生产系统的正确性与合规负最终责任"，本项目在 P0-1/2/4 上不达标）。
- **岗位匹配**：若是**预研/原型/性能分析**岗 → **强 Hire**（探索与产出远超预期）；若是**生产基础设施/交付**岗 → **Hire 但需 3 个月带教**，重点考核：中断/持久化正确性、错误可观测性、安全合规、代码规模控制。
- **带教成本**：P0 修复约 3–5 人日；P1/P2 加固约 2–3 周；合规止损必须在入职首日完成。若团队无人 review 这类系统级代码，风险会外溢。

---

## 6. 面试追问清单（验证"是不是他自己想清楚的"，而非"是不是 AI 写的"）

1. 你的 `attach` 按 Ctrl-C 会发生什么？`manifest.json` 最后是什么状态？（考 P0-1；答不出=没在生产环境真用过）
2. `runlog.Writer.Flush` 在整个采集期被调用过吗？为什么 metrics 有周期 flush 而 spans 没有？（考 P0-2）
3. `on_exit` 里为什么先 `delete` 再读 `value->size`？RCU 保证是什么？（考 BPF 内存模型理解）
4. `blocking_exit` 只在 `cfg->enabled` 时排水，运行中把探针关掉会怎样？（考边界思维）
5. 为什么 futex 用 syscall tracepoint 而不是 kprobe `futex_wait`？（考真实踩坑，答"inline/clone"才对）
6. `cann.bpf.c` 的 tracepoint 偏移在 6.x 内核上还成立吗？你怎么验证/迁移到 CO-RE？
7. `docs/CAPACITY-MODEL.md` 里 `t_entry ∈ [133,1357]` 差 8.7× 的根因是什么？你怎么设计实验收敛？（考分析严谨度）
8. 为什么把 `<TARGET_IP>` 和 `ssh root@...` 提交进公开仓库？你认为这算不算问题、边界在哪？（考安全意识，**最关键**）
9. 报告模板 1.2MB，如果明天要加一个图表，你的改动路径是什么？怎么保证不破坏其他图？（考可维护性）
10. `experiments/go.mod` 为什么带 BOM？这个子模块还能编译吗？（考是否真的跑过全仓 `./...`）

> 评分参考：能答 1/2/3/5/8 且对 8 有清醒认知 → 可放心给中级；只答得出"是什么"答不出"为什么" → 按初级 + 强带教。

---

## 7. 附：本次评估的可复现证据（命令与结果）

| 检查项 | 命令 | 结果 |
|---|---|---|
| 规模 | `Get-ChildItem -Recurse -Filter *.go \| Get-Content \| Measure-Object -Line` | 62,155 行 / 270 文件 |
| 测试 | `go test ./...` | 仅 `TestRenderChartImagesEndToEnd` 因沙箱禁 Chrome 失败，其余全绿 |
| 覆盖率 | `go test -cover ./...` | preflight 91.9% … probes 55.6% … tracefs 8.8% |
| 静态 | `go vet ./...` / `gofmt -l .` | 均零告警 |
| BOM | `[IO.File]::ReadAllBytes("experiments/go.mod")[0..2]` | `EF BB BF`；`go build` 报 `\ufeff` |
| 实验模块被排除 | `go list ./...` | 25 包，无 `experiments` |
| attach 无信号 | `Select-String attach.go -Pattern signal` | 0 处 |
| spans 不 flush | `Select-String internal/probes/*.go -Pattern 'writer\.Flush'` | 0 处 |
| 安装缺 config | 按 install.sh 布局 `validate --config profiles/orinfer.yaml` | `open .../configs/ascend-host.yaml: cannot find`，exit 2 |
| 公网泄露 | `web_fetch github.com/LIRUILONGS/cann-ebpf` + `liruilongs.github.io/cann-ebpf/CAPACITY-MODEL.md` | 均 HTTP 200，正文含 `root@<TARGET_IP>` |
| 版本漂移 | `main.go:20` vs `api.go:15` vs `attach.go` 未传 ToolVersion | 0.7.0 vs 0.6.0-m2 |
| 仓库垃圾 | `Get-ChildItem .analysis -Recurse \| Measure Length` | 7.36 GB |

---

### 总结一句话
**"能做出真东西、且想得很深的实习生；但还没建立'对生产负责'的肌肉记忆——先把公网泄露和中断丢数据这两件事当成入职第一课。"**

---

## 附录 B：面试题参考答案与判分要点

> 用法：先听候选人自己说，再对照"理想答案要点"。**只答"现象/是什么"、答不出"机制/为什么"的，按初级 + 强带教**；能说出机制并主动指出修复方向的，按中级。

### Q1 `attach` 按 Ctrl-C 会发生什么？manifest.json 最后是什么状态？
**理想答案**：
- `attach` 没有注册信号处理（`cmd/cann-ebpf/attach.go` 全线无 `signal.NotifyContext`，只有 `context.WithTimeout`）；而 `sample.go:92`、`stacks.go:146`、`baseline.go:168` 都注册了——**这是旗舰命令的遗漏**。
- Go 对 SIGINT 的**默认动作是直接退出、不执行 defer**，所以 `defer writer.CloseWithError(retErr)`（`run.go:119-123`）不会跑。
- 结果：`manifest.json` 停在 `status=running`、`event_count` 为 0（因为 Flush 从未被调用）、无 `segments` 的 SHA256、无 `summary.json`；bufio 里未落盘的尾段 span（<128KB）丢失；已写进内核 page cache 的部分一般能保住，但没有 fsync 保证。
- 修复：改成 `signal.NotifyContext(SIGINT,SIGTERM)`，把信号转成"提前停止采集"（走 `runCtx.Done()` 分支），保证完整 teardown。
**红旗**：说"会正常保存/会自动 flush"——说明没在任何真实长跑里按过 Ctrl-C。

### Q2 `runlog.Writer.Flush` 采集期被调用过吗？为什么 metrics 有周期 flush 而 spans 没有？
**理想答案**：
- 没有。`internal/probes/*.go` 对 `writer.Flush` 的调用数为 **0**；`run.go:400` 的 `reader.Flush()` 是 ringbuf reader，不是 writer。
- 而 `internal/metrics/collector.go:304/314`、`internal/hardware/collector.go:198/222` 在各自采集循环里**周期性 Flush 自己的 writer**。
- 机制：`Writer.Flush()`（`writer.go:217`）先 `buffer.Flush()` 再 `file.Sync()`，然后才更新 `manifest.EventCount`——所以**不调用 Flush，manifest 的事件计数永远停在 0**，监控/自动化读不到进度，崩溃时丢尾部。
- 这是"API 设计好了但没接线"的典型；修复：`consumeRing` 里按时间/条数节流调用 `Flush`，或起独立 flusher goroutine。
**加分**：能指出这是"耐久性策略在三种产物间不一致"。

### Q3 `on_exit` 里为什么先 `delete` 再读 `value->size`？RCU 保证是什么？
**理想答案**：
- BPF 程序执行期间处于内核的 **RCU 读临界区**（加载器/内核在运行程序时持有 rcu_read_lock 语义），hash map 元素释放走 `call_rcu`/`kfree_rcu` 延迟回收，所以 `bpf_map_delete_elem` 之后到程序返回前，`value` 指向的内存仍有效——**实践上安全**。
- verifier 也不会因为 `delete` 而把 `PTR_TO_MAP_VALUE` 判为失效，所以能通过校验。
- 但这**依赖实现细节**（RCU 延迟释放 + 同一程序内不复用该内存）；更稳妥的写法是**先把 `size/kind` 拷到局部变量再 delete**，语义上无歧义。
**红旗**：说"delete 后指针就悬空了所以会崩"（不懂 RCU）；或"没想过"。

### Q4 `blocking_exit` 只在 `cfg->enabled` 时排水，运行中把探针关掉会怎样？
**理想答案**：
- `on_exit` 里 `blocking_exit` 被 `if (cfg && cfg->enabled)` 包着（`cann.bpf.c:365-366`）。若某函数被运行中关闭，退出时**不会 drain** `tid_state`，该线程 `inflight` 深度不归零。
- 下次 `blocking_enter` 看到 `depth>=1`，只会 `depth+1`（`cann.bpf.c:267`），且**不会**重置 `offcpu_acc/futex_acc`（因为只有 `depth==0` 才清零，`:263-266`）→ 该 tid 的阻塞归因错乱（嵌套被当外层/累积）。
- 唯一兜底是深度到 `BLOCKING_MAX_DEPTH=64` 时强制重置为 1（`:256-262`），或线程退出的 `sched_process_exit` 清理。也就是说**要等 64 次嵌套或线程结束才自愈**。
- 正解：`blocking_exit` 应**无条件**排水（与开关解耦），关闭只影响"是否上报"。
**加分**：能指出这与注释"drain on every exit"自相矛盾。

### Q5 为什么 futex 用 syscall tracepoint 而不是 kprobe `futex_wait`？
**理想答案**：
- 内核可能在个别调用点**内联/复制/clone** `futex_wait`（或经由 PI/requeue 路径走不同符号），基于符号的 kprobe 会**漏采**相当一部分等待。
- `sys_enter_futex` 对**每一次 futex 系统调用**都触发，上下文里有 `op`；用 `op & FUTEX_CMD_MASK` 过滤 `FUTEX_WAIT / WAIT_BITSET / WAIT_REQUEUE_PI` 可获得**完整且一致**的覆盖（含 PI 变体）。
- 代码注释（`cann.bpf.c:468-473`）正好写了这个理由，属于**真踩过坑**的痕迹。
**红旗**：只说"tracepoint 更快"——那只是附带好处，不是主因。

### Q6 `cann.bpf.c` 的 tracepoint 偏移在 6.x 内核上还成立吗？怎么验证/迁移 CO-RE？
**理想答案**：
- **不成立**。代码里 `prev_pid@24 / next_pid@56 / futex op@24` 等是 5.10 aarch64 的 `struct trace_event_raw_*` 布局；6.x 的 tracepoint 结构字段/顺序/类型（如 `prev_state` 变 `unsigned int`、新增字段、padding）和部分 tracepoint 定义都可能变，硬编码偏移会读到错位数据甚至 verifier 拒绝。
- 验证：读目标机的 `/sys/kernel/(debug/)tracing/events/sched/sched_switch/format` 拿到真实偏移；用 `bpftool btf dump file /sys/kernel/btf/vmlinux` 看结构体。
- 迁移：改用 BTF + CO-RE（`vmlinux.h` + `BPF_CORE_READ` / `__builtin_preserve_access_index`），并把 legacy `struct bpf_map_def`（本项目用的）换成 BTF 风格 `.maps`；或在加载时从 tracefs `format` 动态解析偏移并回填。
**红旗**：说"偏移是内核 ABI 固定的、哪版都一样"——直接暴露不懂 CO-RE 存在的原因。

### Q7 `CAPACITY-MODEL.md` 里 `t_entry ∈ [133,1357]` 差 8.7× 的根因？怎么设计实验收敛？
**理想答案**：
- 根因是**"entry 的定义在日志里无法唯一确定"**：用 `resident_bytes/entries`（物理常驻，去重后）得 ~9.33 MB/entry → ~133–155 token；用 `logical_bytes/entries`（逻辑前缀，含共享）得 ~81.4 MB/entry → ~1163–1357 token。两者差约 8.7×，正好对应 `shared_bytes` 的**去重比**（logical = resident + shared，shared 峰值 ~103 GiB）。
- 收敛实验：固定流量，把 `--prefix-cache-mib` 做 8→16→32 GiB 多档 A/B，测命中率与 evictions，用 `Δhit = E_day·t·(1−1/k)/P_day` **反解 t**；或让服务侧直接输出"每 entry token 数"；再用 `cann-ebpf compare` 看命中率上升时 prefill 相关算子时间是否同步下降。
**加分**：能说出"先证伪容量受限假设（改一档若 <0.5pp 提升则说明是 compulsory miss）再决定扩容"。

### Q8 为什么把 `<TARGET_IP>` 和 `ssh root@...` 提交进公开仓库？这算不算问题、边界在哪？
**理想答案（关键题）**：
- **算，而且是合规/安全问题**。仓库是**公开**的，Pages 还把 `docs/` 发布成公网站点（我已实测两个 URL 均 200）；等于把内网/客户 IP、主机名 `<TARGET_HOST>`、容器名、内核指纹、root SSH 调用方式、生产遥测统计**公开可检索**。
- **关键区分**：文档反复强调的"只读操作"是**操作安全**（不改客户系统），和**数据保密**是两码事——"操作只读"不等于"信息可以公开"。即使只是聚合统计（token 数、时延），也可能是客户敏感数据。
- 边界与处理：公开产物只能放**脱敏/合成**数据；真实 IP/主机名/凭据/客户数据永不进公开仓库或 Pages；正确做法是**私有仓库 + 脱敏 + 把用户文档与内部 runbook 分开**（`docs/` 只发布 USER/COMMANDS/ARCHITECTURE），并加 secret-scan / pre-commit 检查。
**红旗（一票否决级）**：说"只是 IP 不是密码，没关系""反正都是只读的"——说明**安全边界意识缺失**，这是本岗位最不能接受的点。

### Q9 报告模板 1.2MB，明天加一个图表，改动路径？怎么保证不破坏其他图？
**理想答案**：
- 现状风险点：`template.html` 是单体（内嵌 ~1.03MB ECharts + ~1768 个函数），所有数据从**单一 `__DATA__` 注入**，`render.go` 用 `strings.ReplaceAll` 拼装；**没有 JS 单测**，全局作用域共享，改一处很容易静默影响别的图。
- 常规改动路径：在 `internal/report` 增加 builder 把数据放进 `Data` 结构 → 模板 JS 从 `__DATA__` 读取渲染。仅加字段风险低，改结构风险高。
- 保证不破坏：加 **`Data` 的 JSON schema/golden 测试**；把 `TestRenderChartImages*` 当作**渲染冒烟**（断言目标 canvas 真渲染出非空像素）；CI 里加 `node --check` 语法校验；重构则拆成 `go:embed` 的 partial + 每图一个 JS 文件，用 `html/template` 或分块拼接取代全量 `ReplaceAll`。
**加分**：能指出"全局 JS 作用域 + 单一 `__DATA__` + 无 JS 测试"才是根因，而不只是"小心改"。

### Q10 `experiments/go.mod` 为什么带 BOM？这个子模块还能编译吗？
**理想答案**：
- BOM 来自 **Windows 编辑器 / Windows PowerShell**（如 `Out-File`、PS5 的 `Set-Content -Encoding UTF8` 默认写 BOM）保存文件所致；首字节 `EF BB BF`。
- **不能编译**：Go 的 module 解析器直接报 `go.mod:1: unexpected input character '\ufeff'`。而且**即使去掉 BOM 也编不过**——`experiments/report-views/*.go` 是 `package report` 却 `import "cann-ebpf/internal/report"`，跨 module 的 `internal` 导入被 Go 规则禁止。
- 更糟：它是**嵌套 module**，根 `go list ./...` 会**静默跳过**，所以没人发现它早就是死代码（`go list ./...` 只返回 25 个包，无 experiments）。
- 正解：删除 `experiments/report-views`，或修 BOM 并并入主 module + `//go:build experiment`。
**红旗**：说"能编译/没注意过"——说明**从没跑过全仓 `go build ./...`**（这一条很能区分"真跑过"和"AI 生成后没验证"）。

### 综合判分
- **能答出 Q1/Q2/Q3/Q5/Q8 的机制**，且对 Q8 有清醒认知 → **可放心给中级**。
- Q3/Q5/Q6/Q7 只答"是什么"、说不出机制 → **初级 + 强带教**。
- Q8 认为"不是问题" → **无论技术多强都要谨慎**（生产基础设施岗直接不考虑）。
- Q10 答"能编译/没跑过全仓" → 说明**缺乏端到端自测习惯**，需要重点观察。
