# 隔离原生终端实测

2026-12-03（北京时间）在本机独立 schema v6、私有监听地址、临时 Codex 用户目录及工作区内完成。daemon 采用已发布的 `ba9f0b6f…`，CLI 和 Worker 采用 v6 候选 `15e65135…`，官方终端为 `codex-cli 0.173.0`。完整工件 SHA、11 项门禁、实际 RPC 元数据和 Task/Run/Journal 摘录见 [observations.json](observations.json)。该批共创建 4 个隔离 Task。正式业务会话未参与。

| 现场动作 | 验收依据 |
| --- | --- |
| 首次初始化后运行 `agent open native-qa --native` | 正式 API 返回单 Run 成功。真实 PTY 渲染官方标题，实际进程参数带固定 Unix endpoint 和该 thread。 |
| PTY 提交前台命令，持锁后从 Control API 派单 | 独立进程核验操作系统文件锁，后台任务在 12.004 秒后仍为 queued、零 Run，Worker online、Codex healthy。释放后真实命令各执行一次，分属两个 turn。后台命令读出的随机值、Codex 回复和正式 Run 回执通过哈希交叉核对。 |
| 官方 RPC 变更推理强度 | OAX 正式模型设置从版本 0 更新为版本 1。官方日志记录了 OAX 客户端的 RPC 方法；旁路探针独立记录了 `thread/read(includeTurns=false)` 的请求与空历史响应。Worker 发出的轻读参数另由候选源码里的 `Health` 与 `joinedStatus` 核验。官方方法日志未记录参数。 |
| 对活动 Run 请求确认恢复，然后终止该隔离 app-server | 忙时返回非零。原 Run 进入 uncertain 后，预览确认进程已退出且 writer 已释放。确认及再次确认返回同一张带 owner、原 Run 与原 thread 的回执。 |
| 重新打开原生终端并派发新任务 | socket 路径相同，目标权限 0600、其受管目录 0700，app-server 及 TUI 均换 PID。原 thread 在新 PTY 实答随机指令，历史回读也包含该答复。新后台 Task 成功，旧 Task 继续保持 uncertain。此次验证覆盖重新打开终端，保持旧 TUI 进程后的自动重连尚未验证。 |

两次早期候选均在派单前失败，原始退出错误及工件 SHA 收录于 `failed_candidates`。首次候选拒绝官方 socket 符号链接。修正后的 main 工件通过 Runtime 自检，随后注册 v6 daemon 时收到 HTTP 400。改用 v6 工件后在同一隔离 daemon 上完成验证。

## 离线复核

从本目录执行。复核程序使用 Python 3.11 或以上版本，仅依赖标准库。

```sh
sha256sum -c SHA256SUMS
python3 verify.py
```

`verify.py` 从摘录重算 11 个条件，核对已排队任务的前后状态、turn 与命令、回执哈希、恢复身份、Journal 顺序位置以及最终 4 个 Task 的状态。RPC 只保留方法、请求编号、连接号和时间。PTY 只导出启动参数、回读匹配、退出码和流的 SHA；模型正文及登录数据保留在入库范围之外。

## 从本机私有原件重建摘录

实际原始证据及其 50 项文件清单位于下列私有目录。上级目录含当次 `fixture.json`、验收驾驶脚本和门禁脚本。以下操作仅校验并读取已保存的记录，适用于复核相同批次。

```sh
raw=/home/sky/.local/state/openagentx/validation/2026-12-03-native-orchestrator/run-qx6y_wtc/step4-e2e/oax4p-cejrk3df
(cd "$raw" && sha256sum -c SHA256SUMS)
python3 extract.py "$raw" | cmp - observations.json
```

私有 `SHA256SUMS` 的 SHA-256 为 `ce7d896fec9dfda4fd504d86c103a50a18a2bec9ceb76fcad1bf8c8b42e2ce28`。同批候选源码位于该 run 的 `v6-beta/source/`。原始 `acceptance.json` 的 RPC 方法计数截至当时写入的官方日志。本摘录取收尾时的 `final-app-server-rpc.json`，包含后续 PTY 回读与日志落盘。使用 `oax-` 请求编号统计 OAX 客户端，包括原生打开前的 OAX 地址核验连接。
