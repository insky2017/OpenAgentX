# caller 受限指挥账号

- 实现：新增 `caller`，继承 viewer 读取能力，不满足 operator/owner。仅创建目标为 `orchestrator` 且没有 `new_session` 的 Task，以及向真实目标为 `orchestrator` 的 Task 追加消息。目标检查发生在 CommandService 调用前。CLI 建号支持 viewer/caller，禁用时验证 owner 密码、事务内复核身份并仅撤销目标的有效 Web sessions。
- 边界：schema 保持 v7，迁移、冻结 ADR、Web、`clients/oaxctl` 均未改动。未扩展角色编辑、任务取消或审批权限。[操作说明](../../../operations/oaxctl.md) · [HTTP 契约](../../../api/http-client.md)
- 隔离验收：真实 CLI 隐藏输入、HTTPS daemon 和未修改的 oaxctl，caller 77 项、viewer 回归 47 项通过。caller 的 Task、追加 Message 与 Mailbox 均已落库，幂等派单没有重复创建。非 orchestrator 写入及其他受禁接口均为 403，拒绝前后业务账本摘要一致；禁用后两份旧 Cookie 为 401，owner 原 Cookie 仍为 200。普通 SSE 通过同一隔离 daemon 的 HTTP 入口验证。追加消息所需在线能力由正式 Worker 注册/心跳协议夹具提供，不消费 Mailbox、不运行模型，不声称业务执行完成。
- 自动检查：`internal/auth/...`、`internal/cli/admin`、`internal/persistence/sqlite`、`internal/api/panel`、`cmd/openagentx` 相关测试通过，`go vet ./...`、release gate 和 `git diff --check` 通过。本批未重跑全仓测试；已有 Console 测试故障见[上一批记录](../2026-12-04-viewer-lifecycle/DELIVERY.md)。
- 首次失败保留：路由初稿使用 Go 1.22 不支持的字段，已改为精确 URL 和 PathValue；旧路由断言仍期待 operator，已更新并复验。HTTPS 第一轮夹具缺在线能力，追加消息返回 400；第二轮未处理心跳的 204 空响应。修正夹具后第三轮完整通过，没有修改产品来放宽运行时检查。

## 上线门禁与当前状态

实现及隔离验收完成；正式安装、daemon 切换和账号开通尚未执行，不能称已上线。当前六个在线域均可开始工作，Quote 离线。候选与现场摘要见 `summary.json`。

当前 Worker 在 daemon 网络调用失败时退出，并不保证保持进程自动重连。用户已明确授权“允许受控切换并开通账号”，采用：本轮正常结束、六域原生 Runtime/业务账本均空闲后，正式 pause 六域；备份数据库及旧 CLI/运行工件；原子安装候选、重启 daemon；逐个正式 resume，核对新代际、原 thread/socket 与精确五个 native pane。只恢复本次影响的视图，Quote 与其他 pane 保持；Web、代理和 ask socket 不变。失败时按实际回执恢复已暂停域，不重跑业务，不重放整个切换。

服务验收通过后以正式隐藏输入 CLI 创建用户名为 `caller`、角色为 caller 的专用账号，再禁用旧 `gemini-ro`。生产口令不进参数、日志或 Git，原 owner 会话及业务账本保持。最终核验 schema 7、真实运行 SHA、六域 readiness、账号角色及会话撤销；实际部署结果另行补齐。

原始证据：`~/.local/state/openagentx/validation/2026-12-04-caller-role/run01/`。含三轮 caller HTTPS 回执、viewer 回归、实际写入核验、测试日志、候选来源清单及切换前只读快照。未处理事项是正式切换与账号开通，不影响本次隔离权限验收结论。
