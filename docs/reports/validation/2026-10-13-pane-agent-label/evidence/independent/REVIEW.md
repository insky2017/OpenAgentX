# pane Agent 标题独立验证

- 结论：本轮候选范围 PASS，无阻断发现。没有安装、提交、修改产品代码或触碰 live 服务。
- 工件：`b21551dde2d8b1f68e570392c6baff552cff8ab4b6fbba15bf7bbe85fcdc58da`。源码以 `5e82727a7b7e88192417faa4d209ab244b2a4e31` 为基线，仅本轮七文件差异；独立逐字节比较基线并核对 manifest 全部 322 文件哈希。
- 两个原生入口：`agent_native.go` 使用 `NativeTerminalLabel`，`command.go` 原生启动分支使用 `NativeTerminalLabel(agentID)`。目标为 `OAX · <agentID> · Codex 原生终端`，Console 两分支未改。
- 安全边界：`domain/identifiers.go` 仅接受 `[A-Za-z0-9][A-Za-z0-9._-]{0,63}`；Fleet manifest 与 BindCurrent 再验，禁止格式表达式与外围空白。实际绑定仅精确当前 pane 0、OAX 非 overview 合法窗口，重复名称/身份冲突维持拒绝。
- 标签失败边界：`setPaneLabel` 保持原 warn + nil，不把标题设置失败升级为阻断 native 调度；身份/窗口保护失败仍拒绝。隔离 tmux 注入 `pane-border-format` 失败并验证告警、身份保留、pane PID 保留和随后修复。
- 来源边界：候选无 `agent new-session` 入口（help 不列出、直接调用 exit 2），无 `agent_session.go`，迁移源码 `CurrentVersion = 6`；未执行数据库迁移。Go metadata 未注入外层仓库 VCS 信息。

## 复现与证据

工作目录：`../release-source`。

```sh
umask 022
/home/sky/tools/go/bin/go test ./internal/fleet ./internal/cli/fleet -run '^(TestIsolatedTmuxNativeOpenIdentity|TestIsolatedTmuxTerminalRepairAndRollback|TestIsolatedTmuxBindCurrentPreservesPanesAndRequiresConfirmation|TestIsolatedTmuxTerminalCapabilityLabelDoesNotChangeLivePane|TestFleetLegacyManifestSelectsNativeCodexAndExplicitConsoleWithoutReplacingLivePane)$' -count=1 -v
```

- `focused-tests-explicit-go.log`：五项聚焦测试、两包均通过，无 skip；native 10 场景使用真实隔离 tmux，记录独立 socket、pane ID/PID 和结果，验证无关窗口全部 options 保持；绑定/重复绑定/显式身份变更验证标题；创建/复用验证现存 Console pane 不被重新标记或替换。
- `candidate-agent-help.log`、`candidate-new-session-rejection.log`、`candidate-build-metadata.log`：候选工件命令输出。
- `result.json`：独立哈希核验、范围和最终判定。
- 首次 `go test` 因当次 shell PATH 未找到 `go` 返回 127，没有运行测试；原输出保留在 `focused-tests.log`。之后使用已核对的绝对路径成功，不覆盖首次失败。

## 验收限制与下一步

- 真实边界是隔离 tmux 的窗口/pane/标题行为；native bridge 通过 OpenNative seam 验证调度，没有运行真实模型、Worker 或 daemon。Console 路由使用既有依赖夹具，不能称为模型 E2E。
- 该批独立验证不证明生产六窗标题已刷新或生产 thread/Worker 连续性；由主代理在安装与六窗原位刷新前后记录精确 PID/thread/pane/窗口状态。
- 无剩余候选阻断；后续可按已授权范围原子安装候选和原位刷新六受管窗口，保持普通窗口不变。
