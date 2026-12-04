# Console 终端任务验收详情

- 隔离基线 `5b42ab9` 原样复现 `review detail did not refresh`，31.60 秒，退出码 1。验收快照已有 accepted，Task 为 succeeded。第二次仅将观察点改为 tmux 实际屏幕，能看到 v7 焦点标题和半行验收信息，备注、焦点下的 Task 结果与 Runtime 回复被截在视口下方。原样复现时连标题也没有显示。
- 根因在时间线排版。viewport 按换行符计算页尾，随后渲染层又按列宽折行并截去超出高度的内容。Console 现在先按显示列宽折行，尺寸变化时重新排版，Home/End 直接定位首尾。验收回执仍触发权威快照读回，reducer 和事务实现沿用基线。修复提交为 `473782a`。
- 最终真实 tmux 屏幕分别显示 accepted v7 和 rejected v8 的回执、同一任务的焦点版本、对应备注、原 Task 结果和 Runtime 回复。正式 TaskSnapshot 和隔离 SQLite 的 Journal 序号 95、101 逐项匹配，同一 Run v2 的执行状态和结果保持 succeeded。续办 Task 正确关联原任务。
- Console 退出码为 0，另外两个 pane 存活。随后通过正式 API 派发第二单，PID 1619017、generation 1 和 Worker instance 与初始 Attach 一致，Worker 完成任务并继续在线。隔离库共 3 个 Task、4 个成功 Run、4 次 accepted 工作投递，各领取一次。清理结束后该隔离 Worker 已停止。
- 真实 daemon、CLI、Worker、SQLite、Unix socket、tmux 与 PTY 配合确定性 fake Runtime。用户服务管理器使用隔离夹具。包回归跳过另一个涉及真实 Codex 的本机身份生命周期场景；本次未验证真实模型推理、正式服务部署或全仓测试。

## 验证记录

工作目录为本子线根目录。Go 为 `/home/sky/tools/go/bin/go`，测试子进程 PATH 含该目录。每次使用独立且短的临时取证路径，长 Unix socket 路径会超出系统限制。

| 检查 | 退出码 | 结果 |
| --- | ---: | --- |
| 环境首次启动 | 127 | 默认 PATH 缺少 Go，测试尚未启动。采用本机现有 Go 1.22.4 后复现。 |
| 原版定向用例 | 1 | PTY 观察超时，31.60 秒。 |
| 原版增加屏幕读取 | 1 | `tmux capture-pane` 确认详情在标题后截断，29.37 秒。 |
| 折行修复首次复验 | 1 | 极窄视口只显示派发回执的最后一行，自动滚动后被新事件替换。两项 TUI 测试已过。 |
| 定向重验 | 0 | 紧凑窗用已有翻页交互核验派发和 steer 回执。完整流程通过，30.19 秒。 |
| 最终三包回归 | 0 | Console 33.528 秒，Console client 0.027 秒，reducer 0.235 秒，包含最终完整真实 PTY 用例 30.13 秒。 |

定向入口为 `go test -count=1 -v ./internal/cli/console -run '^TestIsolatedDefaultProfileWorkflowShowsTaskProgressAndKeepsWorkerResident$'`。最终入口为 `go test -count=1 -v ./internal/cli/console ./internal/client/console ./internal/consolemodel -skip '^TestLocalPeerDailyCLIAndConsoleWorkflow$'`。各轮带超时的准确命令、退出码、关键证据哈希见 [summary.json](summary.json)。

原始证据位于 `~/.local/state/openagentx/validation/2026-12-04-four-ux/console/`。其中 `pane-before.log` 保留基线屏幕，`final/` 包含最终 PTY、两次屏幕、两次 API 快照和只读数据库摘录。该目录的 `SHA256SUMS` 覆盖全部保留文件。仓内清单覆盖本报告和结构化摘要。
