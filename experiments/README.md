# experiments

这里放**不进生产**的实验脚本与方案（shell / python），不是 Go 代码。

> 曾经有一份 `report-views/`（关键路径、slack、roofline、A/B、变化点 builder 的旧副本）。
> 它自带 `go.mod` 形成嵌套 module，根目录 `go build ./...` 会静默跳过，且 `go.mod` 带 BOM、
> 只保留了 builder 而缺少依赖的类型定义，**从未能编译**——已删除。生产实现以
> `internal/report`（`views_v2.go` 等）为准。

这里放的是**实验/维护窗口代码**，不属于生产交付，不参与默认构建，不要在生产环境运行。

| 目录 | 内容 | 状态 |
|---|---|---|
| `device-collector/` | msPTI collector（LD_PRELOAD、device timeline） | 实验；需注入/重启，生产不可用 |
| `profiler-patch/` | vLLM-Ascend profiler 补丁、apply/rollback | 实验；未打通 kernel_details/ops |
| `v4-maintenance-window.sh` | 单次 V4 维护窗口脚本 | 实验；不用于生产 |
| `V4-SINGLE-WINDOW-PLAN.md` | 维护窗口方案 | 实验 |
| `VLLM-PROFILER-PATCH-PLAN.md` | profiler 补丁方案 | 实验 |
| `report-views/` | 不可用报告视图代码（critical path / slack / roofline / A-B / change point） | 实验；已从生产 UI/构建移除 |

生产可用范围见 `docs/PRODUCTION-SCOPE.md`：

- host span / off-CPU / hardware / metrics / report
- `sample`（含 `--npu-smi-ext`）
- `sweep` 客户端 + `load_latency`（有 `sweep.json` 时）
- `diagnose`（host-only）

device 时间线、critical path、slope/slack、roofline、A/B、change point 未达到生产可用，不提供生产入口。
