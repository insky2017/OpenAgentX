# caller 受限指挥账号

- 实现：新增 `caller`，继承 viewer 读取能力，不满足 operator/owner。仅创建目标为 `orchestrator` 且没有 `new_session` 的 Task，以及向真实目标为 `orchestrator` 的 Task 追加消息。目标检查发生在 CommandService 调用前。CLI 建号支持 viewer/caller，禁用时验证 owner 密码、事务内复核身份并仅撤销目标的有效 Web sessions。
- 边界：schema 保持 v7，迁移、冻结 ADR、Web、`clients/oaxctl` 均未改动。未扩展角色编辑、任务取消或审批权限。[操作说明](../../../operations/oaxctl.md) · [HTTP 契约](../../../api/http-client.md)
- 隔离验收：真实 CLI 隐藏输入、HTTPS daemon 和未修改的 oaxctl，caller 77 项、viewer 回归 47 项通过。caller 的 Task、追加 Message 与 Mailbox 均已落库，幂等派单没有重复创建。非 orchestrator 写入及其他受禁接口均为 403，拒绝前后业务账本摘要一致；禁用后两份旧 Cookie 为 401，owner 原 Cookie 仍为 200。普通 SSE 通过同一隔离 daemon 的 HTTP 入口验证。追加消息所需在线能力由正式 Worker 注册/心跳协议夹具提供，不消费 Mailbox、不运行模型，不声称业务执行完成。
- 自动检查：`internal/auth/...`、`internal/cli/admin`、`internal/persistence/sqlite`、`internal/api/panel`、`cmd/openagentx` 相关测试通过，`go vet ./...`、release gate 和 `git diff --check` 通过。本批未重跑全仓测试；已有 Console 测试故障见[上一批记录](../2026-12-04-viewer-lifecycle/DELIVERY.md)。
- 首次失败保留：路由初稿使用 Go 1.22 不支持的字段，已改为精确 URL 和 PathValue；旧路由断言仍期待 operator，已更新并复验。HTTPS 第一轮夹具缺在线能力，追加消息返回 400；第二轮未处理心跳的 204 空响应。修正夹具后第三轮完整通过，没有修改产品来放宽运行时检查。

## 实际上线结果

- 整体验收 `blocked`，停止阶段 `service`。服务切换：`未完成`；账号开通与撤销：`未完成`。不能报告全部上线。
- 未重跑整个部署或业务；已生效动作与受控恢复以私有 deployment-effects.json 为准。

原始证据：`~/.local/state/openagentx/validation/2026-12-04-caller-role/run01/`。`deployment-result.json` 为总回执；服务、账号与推送分别记录。首次失败、隔离回归和实际安装不能互相替代。
