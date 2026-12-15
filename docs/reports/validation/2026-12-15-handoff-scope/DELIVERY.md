# 原会话交接预检范围修正

产品提交 `195c3e174e3535edf31a1db7583483cd656bf732`，候选程序 SHA-256 为 `eb7b3d5d5b335080caa33c558ffa9d7e3c8136149b5d0ff9a0ef20788ef827ba`。沿用 schema 8，前端静态文件与已安装版本一致。

## 原因与边界

- 原检查要求所有后台的历史文件都带有与目录匹配的 `agent_id`。首个缺少该字段的旧快照导致检查提前结束，指挥台把它显示为原草案或会话归属不一致。
- 目标后台仍须通过完整身份检查。其他后台的当前、已接入、初始线程任一指向原会话均拒绝。缺少身份的历史记录只有已关闭、会话明确不同且没有待启动或矛盾引用时才能排除。文件权限、原写者、空闲、登记事务和本人确认要求不变。
- CLI 可定位涉及的后台，指挥台仅显示固定原因。预检通过后仍要由初始管理员[确认交接并启动](../../../operations/codex-agent-entry.md#在指挥台确认)。

## 实测

| 检查 | 结果 |
| --- | --- |
| `go test -count=1 ./...`、`go vet ./...`、发布路径检查 | 退出 0，44 个 Go 包有测试。包括 `TestHandoffStateScope` 和 `TestHandoffPeerRequiresPrivateRegularFile` |
| `npm --prefix web test` 与构建 | 24 + 7 项、PWA 检查和构建通过 |
| 隔离 HTTPS、Chromium 153、Codex CLI 0.177.4 | 桌面与手机检查通过。预检后新增冲突时确认返回 409，页面提示归属冲突且无确认按钮。无关旧记录保留时重新预检、部分失败后恢复及单次登记通过 |
| 隔离 CLI、共享与独立后台 | 共享 17 项、独立 13 项通过。原线程保留，共享写者和旁路会话保持，无隐式派单。使用本地模型响应夹具及隔离用户服务替身 |
| 主机原草案只读复核 | 旧版退出 1。仅归档已退役的支付后台目录后旧版仍在另一份离线历史记录处失败。候选版归档前后均退出 0，回执相同，原写者空闲，允许交接，仍未登记。15 份受保护输入逐一核对一致 |

## 交付与复核

私有目录为 `~/.local/state/openagentx/validation/2026-12-15-handoff-scope/`。其中 `proof.sha256` 的 SHA-256 为 `c33e31b4e9537592718399ed9a51d2dc386c90ae802ea13fbc694856960ed2db`。可复核 `web03/`、`proof/{shared01,dedicated01}.json`、`proof/archive.json`、`proof/candidate-*-archive.json` 和 `read-only-check.json`。

提交时发布预检通过，8 个后台在线。全空闲检查退出 1，CLI 与 attach 均显示当前执行者为 `READY_BUSY`，其余 7 个可开始工作，Quote 保持离线。发布须通过 `oax-deploy` 等待本轮释放，最终状态以独立部署收据及私有目录的 `result.json` 为准。此报告不认定已切换或已完成用户交接。
