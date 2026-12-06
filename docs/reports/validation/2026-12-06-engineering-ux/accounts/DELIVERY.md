# Batch U5：本机账号列表与远程审批/取消

- 已交付 `openagentx user list [--db PATH] [--json]`：SQLite `mode=ro` 打开现有库，校验 schema v7，不创建或迁移；仅查询用户名、显示名、角色、有效启禁用状态及时间。不选择密码哈希、会话或凭据列。
- 已交付 `oaxctl approve/reject/cancel`：显式正整数 `--expected-version` 来自 **task.version**；原有 CSRF、稳定幂等键、禁止自动重发和 owner/operator 授权不变；空或不匹配响应拒报成功。caller/viewer 由服务端拒绝。
- 真实探针发现原审批接口忽略任务版本：`stale-probe-5/result.json` 的 task.version=3 / expected_version=103，HTTP 200 且决定落库。修复提交 `5e4bd8e` 在同事务内先匹配幂等回执，再核任务版本，保留原 native RunAttempt 版本、状态及角色校验。
- 最终隔离 HTTPS 验收 **109 项通过**；owner/operator 各自批准、拒绝和取消真实落库，过期版本拒绝；caller/viewer 使用有效/过期组合均优先 403，业务表不变；同 key 原请求及结算后重放无重复，改变决定同 key 冲突。Worker 协议夹具真实领取/接受审批投递并结束隔离 Run；不代表真实模型应用了审批。
- 定向 Go（admin、sqlite、controlplane、panel 的审批/账号相关测试）通过；删除隔离表的密码哈希列后安全投影仍可工作，schema 校验单独验证；oaxctl HTTP 契约 **9 项通过**。新脚本：`scripts/validation/accounts_control_acceptance.py`。
- 候选工件：`/home/sky/.local/state/openagentx/validation/2026-12-06-engineering-ux/accounts/candidate-openagentx`，SHA-256 `741fc37fe2ee29c8d32a958adac4d707302c06664baff0c356454df8bc827ef3`。所有长日志与 JSON 原始记录位于 `/home/sky/.local/state/openagentx/validation/2026-12-06-engineering-ux/accounts`；私有库、证书、会话、daemon 日志路径见 `summary.json`。daemon 已退出，未安装、部署、重启或访问正式业务。

## 证据与边界

- 最终证据：`acceptance-delivery/result.json`；Go 与 Python 版本为 go1.22.4、Python 3.12.3，TLS 使用 OpenSSL 3.0.13。每条 CLI 的 argv、超时、退出码及脱敏 stdout/stderr、PTY 隐藏输入检查和 HTTP 状态见原记录。凭据仅内存、受控子进程环境和权限 0700 的隔离夹具；不入 argv、报告或 Git。
- 夹具首次失败依次来自 mailbox 字段、可信网络绑定、固定诊断码、receipt 形状、finish 字段、未领取审批 mailbox；保留各次结果。`stale-probe-5` 整体 FAIL 原因是探针成功后的 finish 字段，CAS 缺口由独立记录及真实库证实。初次 Go 暴露旧审批集成样例使用过期版本，已改为真实读回；密码列删除实验原先被完整 schema 校验拒绝，后将安全查询与 schema 检查分别验证。
- 网络声明及 operator 角色为隔离协议夹具：operator 仅在隔离库赋权；其余业务状态通过正式 Control/Worker API。未执行模型、真实浏览器或正式服务验证，不改变 schema、认证或冻结 ADR。
- Web 审批原发送 RunAttempt 版本，需要对应消费者同步为 task.version；主会话安排 web 线修复及真实浏览器验证，集成交付前必须包含该修复。旧内部 repository 方法保留给既有内部调用/夹具；外部 CommandService 强制使用版本化事务入口。

## 下一步

- 主会话合并 U5 与 Web 消费者修复，核对组合后的真实浏览器审批。
- 本批仅代码与隔离验证交付；正式安装部署仍未执行。
