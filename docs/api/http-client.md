# OpenAgentX Web HTTP 客户端契约

本页供远程客户端实现者使用。实际路由和字段以 `internal/api/auth`、`internal/api/panel`、`internal/api/control.go`、`internal/api/observe.go` 为准。`clients/oaxctl` 是此契约的单文件标准库实现。

## 入口与认证

当前外网入口为 `https://agentx.oneaxe.cn`。客户端应使用 HTTPS、固定自身的 `User-Agent`，并在写请求中发送与入口一致的 `Origin`。Cloudflare 对某些默认 Python User-Agent 可能返回拦截响应；具体策略由边缘配置决定。

| 请求 | 用途 | 响应要点 |
| --- | --- | --- |
| `POST /api/auth/v1/login` | JSON `username`、`password` 登录 | `Set-Cookie: openagentx_session=...`，JSON `csrf_token`、`principal`、到期时间 |
| `GET /api/auth/v1/session` | 检查当前会话 | 返回新的 `csrf_token`，旧值随轮换失效 |
| `POST /api/auth/v1/session` | 用户主动操作后按需续期，须携带有效 Cookie 和 CSRF | 剩余不足 12 天才延至 14 天并重发 Cookie，返回有效截止时间 |
| `POST /api/auth/v1/logout` | 注销当前会话 | 需 Cookie 和 `X-CSRF-Token`，成功返回 204 |

Cookie 用于认证，CSRF 令牌用于防跨站请求伪造；它们不是双因子认证。客户端不得将 Cookie、CSRF、密码写入日志、任务内容或 Git。`oaxctl` 使用私有 XDG 状态目录和 0600 文件保存 Cookie 与 CSRF。
客户端查询会话时会保存轮换后的 CSRF；终端输出只包含主体及到期时间。HTTP 重定向会被拒绝，避免认证或写入头随请求跳转。

## 指挥台原会话交接

仅限初始管理员的有效 Web 会话。独立于通用注册接口、MCP 和 CLI 令牌。响应均禁止缓存。

| 请求 | 用途 |
| --- | --- |
| `GET /api/control/v1/handoffs` | 列出本机已确认、尚待交接的 Codex 回执，含草案编号、工作区末级目录、原会话尾号与登记状态 |
| `GET /api/control/v1/handoffs/{agentID}` | 带 `X-CSRF-Token` 预检。查看 `can_handoff` 和 `reason`。通过后获得仅限本次登录与该负责人的一次性 `revision`，有效期 5 分钟 |
| `POST /api/control/v1/handoffs/{agentID}/confirm` | 带 `X-CSRF-Token` 和 JSON `revision`。登录已满 5 分钟须同时发送 `password`，以 `requires_password` 提示。禁止提交配置、命令或路径 |

以 `registered`、`ready`、`can_start_now` 分别判断已登记、已就绪、可立即工作。HTTP 200 也可能只完成登记。预检过期、现场改变或重复提交时返回 409，凭据不足时返回 401 或 403，限流返回 429。断线或失败后先核对现状，禁止自动重放。[操作说明](../operations/codex-agent-entry.md#在指挥台确认)

## 观察接口

这些接口需要有效 Cookie，不需要 CSRF。

| 请求 | 主要响应 |
| --- | --- |
| `GET /api/observe/v1/agents` | `agents` 数组；含身份、`summary`、`workspace_root`、`capabilities` 与 `readiness`，分页字段以响应为准 |
| `GET /api/observe/v1/overview` | `agents`、`workers`、`tasks` 等总览投影 |
| `GET /api/observe/v1/tasks?limit=20&agent_id=...` | `tasks` 列表；每项含 `id`、`status`、`target_agent_id`、`summary` |
| `GET /api/observe/v1/tasks/{task_id}?after_sequence=0&limit=100` | `task`、`events`、`live_after_sequence`、`has_more_live_events` |
| `GET /api/observe/v1/tasks/{task_id}?limit=0` | 无事件正文的详情快照，保留任务、消息、Run、验收与水位；`has_older_events` 表示是否可展开事件 |

详情 `task.version` 是追加消息的并发版本。详情查询采用 `after_sequence` 时按事件序号增量读取；如 `has_more_live_events=true`，继续使用已收到的最后序号读取。等待中的 `waiting_input` 和审批状态不是任务成功。任务终态为 `succeeded`、`failed`、`canceled`、`uncertain`；只有 `succeeded` 可称执行成功，业务效果还要另行核实。

详情省略 `limit` 时仍默认读取 200 条事件；`limit=0` 仅用于无游标快照，与 `after_sequence` / `before_sequence` 同传返回 400。此时 `events=[]`，`snapshot_sequence` 与 `live_after_sequence` 相同；存在历史时返回 `history_before_sequence`，展开可用 `?before_sequence=<该值>&limit=60`，或重新读取 `?limit=60`。历史分页保持正序输出，不能用历史游标覆盖实时续接游标。

Observe JSON 支持 `Accept-Encoding: gzip`，响应声明 `Vary: Accept-Encoding`；`/api/observe/v1/events/stream` 完全绕过压缩，仍为实时 SSE。`overview.workers` 只含每个 Agent 的最新 Worker 实例，不作为历代实例列表。纯续租心跳只更新权威投影，不产生 SSE 事件；观察端可低频刷新投影时间，状态、健康及网络变化仍通过事件通知。

普通 SSE 推送 `agent.created` / `agent.updated` 的安全 `agent` 目录对象，可用 `agent_id` 与 `version` 合并新增频道、更新显示名和职责摘要；不含 ROLE 正文或凭据，也不能据此推定 Worker 已就绪。断线重连后用总览核对权威状态。

`POST /api/control/v1/agents/register` 是本机 UDS 专用管理入口，由 `openagentx agent create` 调用；远程 HTTP/HTTPS 即使使用 owner 也返回 403，不能由 Web 或 `oaxctl` 创建负责人。本机还需 active human owner 与 `console.control` 权限。相同定义幂等成功，冲突拒绝覆盖；CLI 文件准备和注册事务的恢复边界见[共享契约](../plans/2026-12-06-rollout-dynamic-agents.md)。

## 控制接口

写入时带会话 Cookie、`X-CSRF-Token`、`Origin` 和 `Idempotency-Key`。Header `Idempotency-Key` 必须与请求 JSON 的 `meta.idempotency_key` 完全一致。`GET /api/auth/v1/session` 会轮换 CSRF，写入前应保存最新响应。

`caller` 角色的读权限等同 `viewer`，不满足通用 `operator` 要求。它仅可调用以下两个写入口：创建任务时 `target_agent_id` 必须为 `orchestrator`，且 `new_session` 缺省或为 `null`；追加消息时服务端读取真实 Task，确认其目标为 `orchestrator`。越界目标、非空 `new_session`、取消、审批、验收、模型/网络设置、管理性会话撤销及 owner 接口均返回 403。原有 `operator`/`owner` 权限不变。

创建任务：

```http
POST /api/control/v1/tasks
Content-Type: application/json
Origin: https://agentx.oneaxe.cn
X-CSRF-Token: <当前值>
Idempotency-Key: <稳定操作键>

{
  "meta": {"idempotency_key": "<稳定操作键>"},
  "target_agent_id": "pay-service",
  "organization_id": "default",
  "dispatch_mode": "direct",
  "intent": "query",
  "content": "<任务内容>"
}
```

响应包含 `task_id`、`task_version`、`task_status`、`sequence`。`intent` 可为 `query` 或 `mutation`，应与真实任务权限一致。

追加普通消息：

```http
POST /api/control/v1/tasks/{task_id}/messages
Content-Type: application/json
Origin: https://agentx.oneaxe.cn
X-CSRF-Token: <当前值>
Idempotency-Key: <稳定操作键>

{
  "meta": {
    "idempotency_key": "<稳定操作键>",
    "expected_version": 3
  },
  "content": "<补充内容>"
}
```

`expected_version` 必须为正数，并应来自刚读取的 `task.version`。追加普通消息不等于审批决定；审批有独立的 `/api/control/v1/approvals/{approvalID}/decisions` 接口。取消也有独立的 `/api/control/v1/tasks/{taskID}/cancel` 接口，必须发送相应请求体及幂等元数据。`oaxctl approve APPROVAL_ID` / `reject APPROVAL_ID` / `cancel TASK_ID` 均需显式 `--expected-version TASK_VERSION`，支持 `--key` 保持重试元数据；审批与取消需要 owner/operator。

## 重试与等待

弱网下写请求可能已经提交，但响应未送达。重试同一个逻辑操作时必须沿用**同一幂等键和完全相同的请求体**；不能更换键创建第二项任务。追加消息重试还必须沿用原 `expected_version`。`oaxctl` 不自动重试写请求；`--key` 可供人工安全重试，`say --key` 同时要求 `--expected-version`。调用方应保存首次使用的内容、键和版本。

`oaxctl dispatch --wait`、`oaxctl say --wait` 和 `oaxctl wait` 的 `--timeout` 只限制客户端等待时间，不会取消服务端任务，也不会重新派发。等待到时可用任务 ID 继续读取。`uncertain` 是明确终态，不能自动解释为成功。HTTP 错误、网络中断和无效 JSON 必须显式报错，不能据此推断写入失败或成功。
