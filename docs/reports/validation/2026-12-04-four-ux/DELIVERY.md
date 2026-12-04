# 四项 UX 隔离交付

- **结果：隔离集成验收通过，尚未上线。** 从 `5b42ab9e60a21f5649165ad4c7ba417829c25b17` 创建四条独立工作树，各线独立提交。按 Worker → Native → Web → Console 合入 `ux4/integration`，源码整合提交为 `d80405baa71d93cce9cb6ec314cd22f13dad3f26`，合并无冲突。
- 主目录 `main` 仍为原提交。7,560 个 tracked/untracked 文件条目、1,762 个 ignored 条目及主 index 原字节均保持，resident ask 的未提交内容未复制或改动。正式 daemon、七域服务实例、七个 thread 和 65 个 pane 的前后快照一致；Quote 原离线状态保持。本批未派正式任务、部署、重启、推送或合回 main。
- 四线与集成工作树位于 `/home/sky/work/touzi/OneAxe/steadyflow/OpenAgentX-ux4/`。原始证据保存在 `~/.local/state/openagentx/validation/2026-12-04-four-ux/`，仓内仅保留报告、摘要与校验和。

## 实现与独立提交

| 子线 | 分支 / 工作树后缀 | 独立提交 | 根因、结果与证据 |
| --- | --- | --- | --- |
| Worker | `ux4/worker-reconnect` / `worker` | `bd87f20163910b74da457e95cda4e5f29760a2a7` | 连接建立前失败曾经由 errgroup 终止全部循环。现在暂停准入，在原租约内经正式心跳核验实例、generation、fencing 后恢复。短租约到期或身份不匹配则停止；已发送写请求失去回执不重放。详见[子线报告](worker/DELIVERY.md)。 |
| Native | `ux4/native` / `native` | `7a1da2062e65fb4f336d6d131709d6278f3f2271` | 绑定推迟至全部预检通过、实际启动前；tmux 条件写入与补偿保护并发身份变更。独立恢复调用者 termios，支持 `agent resume ID --native` 和唯一既有窗口导航。详见[子线报告](native/DELIVERY.md)。 |
| Web caller | `ux4/web-caller` / `web` | `449556e2d6c398db92cc7b904fa7f47ead28475f`、`92f194024284f6ecafc66aef31e78332d6c938bf` | 拆开发送与任务控制能力。caller 仅向总指挥发送、补充、追问；其他频道明确提示限制；隐藏审批、取消、验收和设置写入口。caller 审批状态使用“等待审批”。详见[子线报告](web/DELIVERY.md)。 |
| Console | `ux4/console-review` / `console` | `473782ae74dcdaf15223d859c60ca50b497e48d5`、`1bcc5d98165759dab953ffe0ceeba7bec847dd53` | 验收已落库，但逻辑行高度与最终折行不同，屏幕裁掉详情。先按真实列宽折行再计算 viewport，补齐 Home/End。保留并加强原完整流程断言。详见[子线报告](console/DELIVERY.md)。 |

产品入口为 [Worker runner](../../../../internal/worker/runner.go)、[租约门禁](../../../../internal/worker/lease.go)、[原生绑定](../../../../internal/fleet/native_start.go)、[原生 CLI](../../../../internal/cli/fleet/agent_native.go)、[已有窗口导航](../../../../internal/cli/overview/navigation.go)、[Web 指挥台](../../../../web/src/main.jsx) 与 [Console](../../../../internal/cli/console/tui.go)。完整变更路径和合并提交见 [summary.json](summary.json)。

## 最终集成验收

全部命令在包含四条子线的干净集成源码上运行。Go 1.22.4，Node 22.23.0，tmux 3.4。Go 权限测试使用进程级 `umask 022`；证据根目录保持私有。命令、退出码、日志哈希见摘要和私有 `integration/*.json`。

| 检查 | 实际结果 |
| --- | --- |
| 相关 Go 包 | 14 包通过，41.367 秒；含 Worker、Worker client、fleet、CLI fleet/overview、nativeterminal、Console/client/reducer、auth/CLI auth、panel、controlplane 与主命令。完整 Console PTY 流程在整合代码中再次通过。 |
| 全仓静态检查 | `go vet ./...`、`./scripts/check-legacy-control-paths.sh --release`、基线到整合版本 `git diff --check` 均退出 0。冻结 ADR 目录零差异，九份原文件 SHA-256 一致。 |
| Web | `npm --prefix web test`：23 项与 PWA 检查通过；`npm --prefix web run build` 通过。 |
| 最终静态资源、真实 Chromium | Chromium 153.0.8010.12，caller 412×915 触控视口，owner/operator/viewer 1280×900。36 项 DOM/交互断言通过，包括角色入口、发送目标、草稿、切频道、离线禁写和 SSE 重连。真实浏览器连接隔离 loopback API 夹具；未冒称真实 daemon 的浏览器权限验收。 |
| 最终二进制、真实 daemon/HTTPS/oaxctl | 仓内 `viewer_user_acceptance.py --role caller` 完整运行，77 项检查通过。schema 7；caller 的 orchestrator 派单/追问可用，其他目标及管理写操作被 403 拒绝；禁用后旧会话 401，owner 会话保持。独立 daemon 已正常停止，无模型 Run。 |
| 最终二进制、真实 PTY/tmux | 同一候选跑 Native 完整脚本，13.458 秒，退出 0。内外普通 Bash、受管根登录 shell 均恢复完整 termios；真实 exec 失败恢复名称/标记/选项；锁拒绝与错误 profile 非零；实际客户端跳转至唯一已有 pane 且原根 PID 不变。协议为私有 UDS/RPC 夹具，HTTP 全 GET，4 次只读 `thread/read`。 |
| Worker 安全回归 | 子线两包全量 `-race` 通过。正式 handler/SQLite 夹具中，已提交 claim 的 EOF、reset、deadline 各为 1 次请求、1 次提交、0 ACK；暂停前后收到的原 claim 只推进一次 BeginAttempt。整合版本再次通过这些回归。 |

关键用例包括 `TestWorkerReconnectRestoresAdmissionAfterVerifiedHeartbeat`、`TestWorkerReconnectDoesNotReplayCommittedClaim`、`TestWorkerReconnectHoldsCommittedMailboxClaimThroughReadLoss`、`TestNativeBindingVerificationDoesNotOverwriteUserEdit`、`TestNativeStartFailurePreservesPaneOwnership` 和 `TestIsolatedDefaultProfileWorkflowShowsTaskProgressAndKeepsWorkerResident`。

实际未运行的可选真实 Codex 场景：主动排除 `TestLocalPeerDailyCLIAndConsoleWorkflow`，未配置专用环境的 `TestInheritBindingRealCodexRejectsLocalModeChange`、`TestReadOnlyNativeProfileProbe` 按原规则跳过。未验证真实活跃模型 Run/五个前台的跨重启无损连续性，也未测试 mTLS 中断。没有以静态结果替代本批要求的真实 PTY 或浏览器。

首次失败和复验均保留在各子线报告：Worker 原版 0.14 秒退出、Console 原版详情不可见、Native 原有测试 seam 与 umask 的修正、浏览器首次环境访问失败等。集成阶段未发生产品测试失败；私有主现场比较器首次使用了与基线不同的缺失标记（missing/absent），修正比较表示后确认文件未变；既有 caller 夹具有九条预期 HTTP 403 覆盖文本 status 字段，保留原记录并另存规范化摘要，没有重跑或改夹具。

## 可交付候选与保护记录

- 二进制：`~/.local/state/openagentx/validation/2026-12-04-four-ux/integration/openagentx-candidate`。
- SHA-256：`e27bd4a33a58114affe1462658b5dd7f53afdf59434dacc95d99dab071df429d`。
- 构建：`go build -trimpath -buildvcs=false -o <候选路径> ./cmd/openagentx`。linked worktree 的默认 Go VCS 会识别外层仓库，因此显式关闭该信息，用整合 commit、Git tree `85ec80c3010d258ed150a8d06a431ad214989963`、构建命令和文件 SHA 绑定来源。后续本交付记录提交不改变产品源码。
- Web 产物位于集成工作树 `web/dist/`，八件文件 SHA 见 `integration/candidate.json`。浏览器复验使用这些产物；正式静态目录未更新。
- 私有总入口：`integration/acceptance.json`、`integration/SHA256SUMS`。真实 HTTP 记录：`integration/caller-api/result.json`；PTY：`integration/native-pty.log`；浏览器：`integration/browser/browser.json` 与两张手机截图。
- 主现场保护：`main-before.json`、`main-after.json`、`main-index-before`。正式进程保护：`production-before.json`、`production-after.json`。源码归属：`integration/scope-audit.json`。各分支均干净；提交列表及实际合并顺序已保存。

## 后续合并与上线建议

1. 本批 35 个变更路径与开始时 resident ask 未提交路径没有直接交集，但 Worker 准入/超时、Native 权威 thread 导航与 resident ask 存在语义关联。先由负责人完成 resident ask 的独立交付，再把本批分支整合并复验其排队、超时和祖先环路链路；不能用本候选覆盖尚未纳入的 resident ask。
2. 获得后续上线授权后，由 Guardian 按最终整合源码重建并核对 SHA。先检查各在线领域空闲，再选择空闲 Worker 试点，逐域滚动；自身 Worker 最后处理。CLI 与静态 Web 可同步安装，新开前台核验导航和 TTY 恢复。此次无 daemon、鉴权、schema 改动，不因此安排额外 daemon 重启。
3. 每次切换核验运行工件、readiness、原 thread/pane 和后续接单。对已发送写操作的不确定结果保留账本并停止自动重放；不可恢复的 tmux 转义名称在绑定前拒绝。上述限制是本批明确边界，不承诺覆盖真实模型在途 Run。
