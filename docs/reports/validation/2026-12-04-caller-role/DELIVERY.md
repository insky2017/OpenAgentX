# caller 受限指挥账号

- 实现：新增 `caller`，继承 viewer 读取能力，不满足 operator/owner。仅创建目标为 `orchestrator` 且没有 `new_session` 的 Task，以及向真实目标为 `orchestrator` 的 Task 追加消息。目标检查发生在 CommandService 调用前。CLI 建号支持 viewer/caller，禁用时验证 owner 密码、事务内复核身份并仅撤销目标的有效 Web sessions。
- 边界：schema 保持 v7，迁移、冻结 ADR、Web、`clients/oaxctl` 均未改动。未扩展角色编辑、任务取消或审批权限。[操作说明](../../../operations/oaxctl.md) · [HTTP 契约](../../../api/http-client.md)
- 隔离验收：真实 CLI 隐藏输入、HTTPS daemon 和未修改的 oaxctl，caller 77 项、viewer 回归 47 项通过。caller 的 Task、追加 Message 与 Mailbox 均已落库，幂等派单没有重复创建。非 orchestrator 写入及其他受禁接口均为 403，拒绝前后业务账本摘要一致；禁用后两份旧 Cookie 为 401，owner 原 Cookie 仍为 200。普通 SSE 通过同一隔离 daemon 的 HTTP 入口验证。追加消息所需在线能力由正式 Worker 注册/心跳协议夹具提供，不消费 Mailbox、不运行模型，不声称业务执行完成。
- 自动检查：`internal/auth/...`、`internal/cli/admin`、`internal/persistence/sqlite`、`internal/api/panel`、`cmd/openagentx` 相关测试通过，`go vet ./...`、release gate 和 `git diff --check` 通过。本批未重跑全仓测试；已有 Console 测试故障见[上一批记录](../2026-12-04-viewer-lifecycle/DELIVERY.md)。
- 首次失败保留：路由初稿使用 Go 1.22 不支持的字段，已改为精确 URL 和 PathValue；旧路由断言仍期待 operator，已更新并复验。HTTPS 第一轮夹具缺在线能力，追加消息返回 400；第二轮未处理心跳的 204 空响应。修正夹具后第三轮完整通过，没有修改产品来放宽运行时检查。

## 实际上线结果

- 最终复核通过：产品源码 `d0ad30c215d81cd395e0cacadb86b557fcdf79a0`，正式 daemon、CLI 和六个在线 Worker 实际 SHA-256 均为 `6bb7dfd1e0a68f08f124183b64812734a79380dd2251bbfd8f91e9d9f3c17710`，schema v7。
- 六域均可开始工作：orchestrator G45、Identity G30、Voice G30、Rhythm G28、Pay G32、OpenAgentX G28；Quote 保持离线。原七个 thread、配置和 Web 不变，原 Task/Run/Mailbox 记录逐项比对无变化。
- 已创建用户名 `caller`、单一 caller 角色。真实公网 HTTPS 上，未修改的 oaxctl 完成 login/whoami/agents/tasks/show；非总指挥写入返回 403。已正式禁用 `gemini-ro`，其旧 Cookie 的读取与写入均返回 401，caller 会话仍为 200。owner 账号及既有会话撤销状态保持。生产没有派发测试业务。
- 密码为强随机值，仅在本机私有交付文件中保存，权限 0600；没有进入聊天、日志或 Git。
- 当前原生视图为 `%103`、`%83`、`%172`、`%164`、`%154`。通过内核 Unix socket 两端 PID 核对，五个前台均连接当前各自 app-server，原 thread/socket 保持。四个旧视图的重连未重启 daemon/Worker，当前开发窗与兄弟 pane 不变。

### 首次切换及收尾边界

首次切换在 `resume orchestrator` 约三分钟后退出 1，自动脚本停止，原 `deployment-result.json` 的 blocked 回执保留，不把后续成功倒写到第一次结果。后续现场核验确认 daemon 与六 Worker 已运行候选；账号操作前未再重启服务。

首次生产账号创建已成功，但 Cookie 验证夹具的函数名遮蔽模块名导致 AttributeError。修正私有验证脚本后复用既有账号与密码完成验证，没有重复建号。随后确认四个旧前台仍断开，只对这四个精确 pane 恢复直连并验证连接。旧的 queued 内部失败通知已经正式取消，避免再次发送过期结论；没有取消业务任务。

原始证据：`~/.local/state/openagentx/validation/2026-12-04-caller-role/run01/`。最终以 `final-acceptance.json`、`account-final-result.json`、`four-view-result.json`、`final-readiness.log` 为准，原失败与超时记录均保留。
