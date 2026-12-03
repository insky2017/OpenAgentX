# 原生直连单一架构源码交付

- 本轮基于 `7afdd22`，在独立 `codex/native-only-20261203` 分支实施。产品只保留官方 `codex resume --remote` 前台；删除旧入口、RPC 代理、伪输入回执、事件重排和对应旧桥测试。小型 `internal/nativeterminal` 仅负责正式身份、会话、socket/PID、thread 和锁校验及启动官方客户端。
- `agent open --native` 必须取得正式 AgentSession；不再将旧 daemon 的 404 或本地缓存 thread 当作权威会话。首次未初始化仍可通过首个正式 query 建立 thread。模型设置旁路始终提交 `ExpectedThreadID`，不再降级成无 thread 校验的旧写入。
- 保留单 view `terminal.lock`、继承给官方进程的 OFD 发布锁、v7 原子会话发布和 `recover` 原协议。此次没有删除 handoff 功能、改变历史 uncertain 或改写冻结 ADR。
- 最终构建 SHA-256 为 `76a53d5d0b4d3f63afe1445361cc5cc8257f244b532f7bcf1290f8ae0aa4ecad`。真实隔离 Codex `0.173.0`、daemon、Worker 和官方 TUI 两次打开/退出通过；这一 fixture 最终仍为一个成功 query Task、一个成功 Run、同一 thread，零 CLI token 和零 credentials 文件。
- 活跃帮助、当前使用文档、发布扫描和当前验证入口已同步。历史图册加批次提示，删除代码的历史引用指向固定 Git commit；历史脚本仅从正式入口清单退役，不改写旧 evidence 或其 SHA256SUMS。
- 本批仅交付源码与隔离验证，未安装或重启正式服务，未操作用户 tmux。独立分支不是已合入 main，也不是生产升级完成。

## 验收证据

| 检查 | 结果与实际证据 |
| --- | --- |
| 官方前台真实归属与退出 | [最终原始报告](evidence/attempt-06/native-auth-report.json)：官方 child argv 精确连接 Worker endpoint 与权威 thread；SO_PEERCRED PID/UID、server/client 实际 exe SHA 相符；单 view 锁确实占用；两个根 PID `3894799` / `3895407` 的 `/quit` 退出码均 0；daemon/Worker 均正常退出。 |
| 真实显示与同一 query | [第一次 PTY](evidence/attempt-06/native-0.pty.txt)、[第二次 PTY](evidence/attempt-06/native-1.pty.txt)、[正式任务快照](evidence/attempt-06/initialization.json)。先看到官方标题和恢复的历史再检查归属，避免把 CLI 状态摘要当作 TUI。Task `task-fc55d0de-4938-4478-ab19-259bbfe4eb10` / Run `run-7586423b-924e-4792-91dc-49ed52ab1ee4`；复验直接复用该 query，没有重发。 |
| 受影响 Go 集成与协议回归 | [affected 日志](evidence/go-affected.txt)：nativeterminal、CLI Worker、Fleet、Codex 全部通过；新的真实 Unix HTTP/config/lock 集成 fixture 覆盖缺失会话端点、空会话、错 Agent/backend、pending handoff、旧/uncertain runtime、缺控制权限，并检查失败无写入、锁释放。fixture 的服务响应不是模型 E2E。 |
| v7、持久化与 API 并发边界 | [race 原工具记录](evidence/go-race-tool-record.txt)：nativeterminal、Worker、Codex、SQLite、panel 均通过。保留现有会话发布、锁竞争、CAS/幂等、旧历史和 rollback 测试。 |
| 构建与静态核查 | [构建来源](evidence/build.json)、[产品 Go 源码哈希](evidence/product-source-sha256.json)、[go vet 原工具记录](evidence/go-vet-tool-record.txt)、[发布门禁](evidence/release-gate.txt)、[帮助与移除参数实测](evidence/cli-help-and-removed-flag.json)、[当前链接 57 项](evidence/current-doc-links.json)。 |
| 保留边界与清理 | [冻结 ADR 哈希](evidence/frozen-adr.json)逐个与 `7afdd22` 相同；[自建进程和临时 auth 清理](evidence/owned-cleanup.json)。私有完整目录：`~/.local/state/openagentx/validation/2026-12-03-native-only/`。 |

Go race / vet 文件是执行工具返回内容的原样摘录，包含执行 session 和退出码；不是后来另跑的日志。真实运行证据由脚本直接记录，最终脚本 SHA 与最终报告一致。证据目录的 [SHA256SUMS](SHA256SUMS) 覆盖本批文件；历史报告未改动。

## 首次失败与收敛

1. [attempt-01](evidence/attempt-01/native-auth-report.json) 与 [attempt-02](evidence/attempt-02/native-auth-report.json)：旧夹具用本机免登录身份读取 Observe 接口得到 403，清理时 Worker 的在途 BeginAttempt 返回 context canceled。两次后停止该读取路径，改用 ConsoleTaskSnapshot；没有将失败记作模型成功。
2. [attempt-03](evidence/attempt-03/native-auth-report.json)：正式 query 已成功；夹具把 `agent open` 的状态摘要标记误认为官方 TUI 已渲染，过早检查 child 归属。改为必须匹配 `OpenAI Codex` 后的恢复内容。
3. [attempt-04](evidence/attempt-04/native-auth-report.json)：真实官方打开、归属、锁与 `/quit` 已通过；第二次打开前因夹具局部 `args` 覆盖参数对象而失败。改名后仅复用原 fixture，不创建新 Task。
4. [attempt-05](evidence/attempt-05/native-auth-report.json) 完整通过；随后仅帮助文案收尾，重建最终工件并复用同一 fixture 得到 [attempt-06](evidence/attempt-06/native-auth-report.json) 完整通过。

## 下一步与未覆盖项

- 主代理把此完整提交合入 `main`，与其 tmux shell/status 修复联合验证；再按实际运行证据决定部署。此 worktree 未替主代理执行正式库副本迁移、重启或生产切换。
- 合入后从 main 同步工程外阅读副本：`python3 docs/design/render_architecture.py --reading-dir /home/sky/Documents/ChatGPT/OpenAgentX`，事件图副本按现行链接适配规则同步。独立 worktree 不改外部阅读副本，以免产生指向临时工作树的来源链接。
- 已适配的完整 `agent_session_handoff_e2e.py`、总览长流程和模型菜单流程本批未重新跑真实模型矩阵；其源码适配、Go 集成/race 与本次直连验收分开陈述。取消/重连全部组合、跨平台与生产业务效果不在本批结论内。
