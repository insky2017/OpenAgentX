# 本机创建和禁用只读账号

- 产品提交 `e6070a7`，正式 CLI 的 SHA-256 为 `b0c10dc67d5f06883887420bf93ba28efccfc9b58b3e2a3c2e1c6f7605d71138`。上线前后比对了 daemon 与六个在线 Worker 的 PID、进程启动时刻及运行文件哈希，七个原进程均连续，数据库仍为 v7。[工件与验证清单](summary.json)
- 本机 owner 使用隐藏密码确认身份后，可以创建单一 `viewer` 角色的账号或按用户名禁用 human viewer。新密码输入两次，使用 Argon2id 保存。禁用在同一事务内更新用户、主体及该用户的有效 Web 会话，写入 owner 署名的审计事件。原有 viewer 也可通过该入口禁用。[操作方法](../../../operations/oaxctl.md#给远程读者开通与收回访问)
- 正式只读账号已经建立。本机通过公网 HTTPS 携指定的 User-Agent 用已安装的 `oaxctl` 完成登录、身份读回、7 个 Agent 的列表和任务列表读取。本次验证会话已单独登出。用户云沙箱的真实出口和正式账号用毕后的禁用、旧 Cookie 复验仍待联调。

## 验收

- 独立验证使用与安装件逐字节一致的 CLI、隔离 v7 daemon、真实 PTY、HTTPS 和仓库的 Python 客户端。46 项断言覆盖 23 次记录的 HTTP 请求。viewer 可以读取已知 Task，派单收到服务端 403，任务数保持。拒绝禁用 owner。禁用 viewer 后，两份独立旧 Cookie 均收到 401，原 owner Cookie 仍为 200。重复禁用时四张表的内容摘要一致。[复核脚本](../../../../scripts/validation/viewer_user_acceptance.py)
- CLI 和事务专项核验了错误密码、弱密码、越权角色、重名、原有 viewer、并发操作、故障回滚和初始 owner 的识别。最终 `go vet ./...` 和 `./scripts/check-legacy-control-paths.sh --release` 退出 0。冻结 ADR、迁移、鉴权、Web 和远程客户端源码无变更。
- 最终 `go test ./...` 唯一失败为 Console 的 `review detail did not refresh`。改动前的 `39bd434` 隔离源码也在同一断言失败。首轮全仓测试另有旧夹具未提供初始 owner 事件载荷，以及隔离 Quote Worker 恢复等待网络超时；修正账号夹具后，最终全仓运行两项均通过。首次尝试、基线对照和最终日志分别留存。
- 实现由已登记的 OpenAgentX 专家完成，原 mutation Task 的 Run 成功，Task 按业务副作用规则保留 `uncertain`。本批交付依据是工作区源码、独立端到端验证、正式审计和公网客户端读回。原始记录保存在本机 `~/.local/state/openagentx/validation/2026-12-04-viewer-lifecycle/run01/`，摘要列出各证据的 SHA-256。
