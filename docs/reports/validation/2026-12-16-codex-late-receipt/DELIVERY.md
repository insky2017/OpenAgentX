# Codex 长上下文整理与迟到答复

- 代码 `3f9aabff3b77efb9717c1835f922026a39543a27`，schema 8 不变。本页记录隔离验收和现场只读核验。实际发布、备份、原答复回读和逐域验收以本机收据为准。
- 现场原轮次在确认输入前整理上下文约 84 秒。旧版约 10 秒后就将派单记为无法确认，随后原生窗口生成了最终答复。只读核对原 Run、原输入和唯一完成轮次，找到 7,058 字答复。未从窗口文本推断归属。
- Worker 在等待输入确认时释放适配器锁，保留本次执行的占用。上报整理阶段，只有原 Run 和完整输入核对成功才进入执行态。没有可信归属时保持不确定，不重派。
- 本机 owner 可先用 `agent recover` 预览，再确认补回。Worker 与控制中枢分别校验原共享进程、会话、工作区、轮次和空闲条件。事务内复核租约、输入与原账本，只补任务答复和审计，不改变原 Run 和异常结论。指挥台显示“答复已找回”，MCP 区分答复与执行效果。见[操作说明](../../../operations/codex-agent-entry.md)。

## 验收

1. 旧版在 10.06 秒复现提前失败，并阻塞健康检查。首次隔离演练成功补回答复，但仅等待在线状态超时。更正演练顺序，等后端解除隔离后再通过 `agent resume --no-open` 核验当前代网络。第二次演练通过。
2. 最终包在独立 HOME、数据库、服务端口和 Worker 下复验。使用实际 Codex 0.178.0 app-server 与本机可控的 Responses 响应。旧 Worker 产生不确定状态，新 Worker 在同一会话核验、补回一次，原任务仅一个 Run。下一条新问题整理 84.2 秒，跨租约仍可续租，最终成功且只执行一次。23 项检查通过，隔离进程均退出。
3. 隔离 HTTPS 下 Chromium 390×844 和 1280×800 实测，单次文档加载内显示找回的原答复、新轮次的整理阶段和完成状态。Web owner 直接请求本机恢复入口返回 403。未用真实模型重复发送现场问题，未验证已安装 PWA 旧缓存的更新时机。
4. `go test -count=1 ./...`（44 个包）、定向 `go test -race`、`go vet ./...`、`scripts/check-legacy-control-paths.sh --release`、Web 33 项测试、PWA 检查及前端构建均通过。原有 ADR、历史报告及未跟踪审计文件保持原状。

## 核验位置

本机目录 `~/.local/state/openagentx/validation/2026-12-16-codex-late-receipt/`。隔离证据见 `e2e03.evidence/result.json`、`e2e03.evidence/browser/observations.json` 和同目录截图。初次失败见 `before.log`、`e2e01.log`。现场切换状态见 `receipt.json`，最终结果以 `RESULT.md`、`recovered.json`、`readiness-final.txt` 和部署工具原始收据为准。

| 工件 | SHA-256 |
| --- | --- |
| `release/openagentx` | `35d56362e385264b0f99b690a66aa5678415040b62191981a15ca8a1bdc211fa` |
| `release/web/assets/app.js` | `f432c1c1f5a8d7ec77e7c1c4eb241fa718922f5be30fbe726de1b1ee895dafae` |
| `release/manifest.json` | `265d5c2a07a0f354fe88c29bc8542a89ee364de1ff6c69ba20c97f78322f81bc` |
