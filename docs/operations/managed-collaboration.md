# 托管领域负责人：终端工作与协作

日常跨域核对使用同步 `openagentx ask`；需要原有异步收信、答复与续办协议时，使用下文 `collaborate` / `external`。两条路径的前置条件不同。组件与权限见[现行架构](../ARCHITECTURE.md)。

## 使用者看到什么

`OAX:<agent-id>.0` 是直连官方 app-server 的 Codex 原生窗口。前台输入直接进入同一 thread，不自动登记 OAX Task；Web、`dispatch` 和常驻 `ask` 通过控制中枢生成持久 Task/Run。关闭前台不会停止 Worker，重开仍使用该负责人的主会话。

## 日常同步询问

```sh
openagentx ask pay-domain "支付回调有哪些字段？"
```

将示例 ID 换成已在线且有主 thread 的目标。调用经同 UID 本机 UDS 免登，不需要 roles.json、scope、双方 peers 或手填 key。目标 Worker 以 `intent=query` 在原工作区和主 thread 执行，前台可观察；调用方在当前轮读取 stdout 答案继续工作，不新增结果消费任务。忙时排队，离线、暂停或排空时拒绝；超时仅撤销仍 queued 的本次任务，已 running 返回 task_id 后继续执行。服务端事务拒绝自环与活跃祖先链环路。

只读提示词要求核查、作答、不改文件或服务；这是软约束，不是 OS 沙箱。命令选项与任务上下文见[常驻询问契约](../plans/2026-12-04-resident-ask.md)及 [oax-ask Skill](../../skills/oax-ask/SKILL.md)。

## 一次接入

1. 用 `agent add --runtime codex ...` 新建领域负责人；已有 CLI 按[Codex 接入指南](codex-agent-entry.md)交接，确认旧宿主结束当前轮并释放 thread writer 后再 resume；idle 或停止 turn 本身不证明 writer 已释放。
2. 核验 `agent status <id>` 可开始工作。新登记身份可由首项正式 Task 建立主 thread，也可由本机 owner 显式执行 `agent create --open` 无模型初始化空 thread；迁入身份复用已核验的原 thread。创建会话或打开窗口不代表已完成业务任务。
3. 有主 thread 后可用 `agent open <id> --native` 打开官方前台，日常用 `ask` 查事实、`dispatch` 派单。后台自行等待，无需模型定时检查收件箱。

## 可选：原有异步协作协议

此节适用于 `collaborate ask`，不要求同步 `openagentx ask` 完成这些设置。由 Worker 托管的 Agent 可用 `openagentx collaborate instructions --agent <id>` 取得当前身份可用的精确命令；仍在原 Desktop 或 CLI 中工作的 Agent 用 `openagentx external inbox --agent <id>` 收信，见[原宿主收信与答复](external-session-entry.md)。

异步咨询保存为对方待办，对方空闲后答复，结果回来后可安排请求方只读续办。无消息时只有程序等待，不会定时叫模型检查收件箱。

以下使用新建的示例 Agent `app-domain` 与 `pay-domain`，不指向当前两个业务身份。职责目录是组织级完整规则列表；已有目录时先读取并合并现有规则，不能用示例覆盖。

```json
{
  "organization_id": "default",
  "rules": [
    {"scope": "app.entitlements", "owner_agent_id": "app-domain", "description": "应用权益与用户映射，只回答本域问题"},
    {"scope": "pay.payment_api", "owner_agent_id": "pay-domain", "description": "支付接口与回调协议；不负责应用权益和数据迁移"}
  ]
}
```

```sh
# 管理员：首次目录 revision 为 0；已有目录用实际 revision。
openagentx collaborate roles --owner --organization default
openagentx collaborate roles apply --file /absolute/roles.json --expected-version 0
openagentx collaborate enable --agent app-domain --peers pay-domain
openagentx collaborate enable --agent pay-domain --peers app-domain
openagentx fleet up
```

`enable` 从本 Agent 的真实 SessionBinding 验证 thread；已有绑定需要 `--expected-generation <当前值>`。凭据自动保存在专用文件，不需要复制给用户。`automatic_delivery=true` 只表示启用托管投递，在线状态另查 `agent status`。新签发的 `managed` 凭据有效至撤销，`external` 凭据默认有效 30 天；旧有限期限凭据仍按原期限执行，不自动延长。过期或需轮换时由管理员核对绑定代次后重新启用；旧代次待办可能进入需核对状态，宜在空闲时办理。

### 异步发问、回答与观察

让 app-domain 用自己的身份执行：

```sh
openagentx collaborate instructions --agent app-domain
openagentx collaborate ask --agent app-domain --to pay-domain \
  --scope pay.payment_api --key payment-contract-01 \
  --content-file /absolute/question.md
openagentx collaborate status --agent app-domain --message <message_id>
openagentx collaborate inbox --agent app-domain --all
```

`--key` 表示同一次发问；网络断开后重发相同正文和 key 会取回同一个消息与任务。新的问题用新 key。可带 `--origin-task` 关联具体来源任务，省略时关联启用协作时的会话任务。自定义 profile 使用 `instructions` 输出的 socket/session-file 路径。

答复方直接在当前轮给最终答案与证据，后台替它关联发送，不能再手动 reply。同一领域 Worker 忙时持久排队；同 Agent 的协作任务使用登记时的 backend/thread，不能退回其他后台新建会话。请求方消费结果后协议结束，不自动再次回信。消息中的 `task_id` 与 `managed_state` 可核对实际处理；query 成功表示有效回复已交付，不代表发生了业务变更。当前完整答复上限为 32 KiB，事件与错误摘要仍为 4 KiB；实际超限保持 `uncertain`，不伪报成功。

`external inbox --watch` 可在额外终端观察消息，但不是启动协作的必需步骤，也不会调用模型。

### 异步协作遇到问题时

| 现象 | 含义与处理 |
|---|---|
| `queued` | 已入持久待办；检查目标 Worker 是否在线、是否正执行其他任务 |
| Worker online，但任务始终 `queued` | 再查 `agent status <id>` 的运行环境就绪状态；若提示 `agent resume`，执行 `openagentx agent resume <id> --no-open`，就绪后原待办继续，不要重发咨询 |
| `needs_review` | 任务失败/取消/结果未知，或职责、绑定、backend发生变化；核对 Task/Run/Journal 后决定下一步，系统不自动重复原任务 |
| scope/owner 拒绝 | 从职责目录找正确 Agent；通信 peer 白名单不等于可回答任意领域 |
| 终端关闭 | 后台仍可处理消息；用 `agent open <id> --native` 重开 |
| Fleet 旧 pane 仍是 Console | 现有活 pane 被保留；先退出该前台，再运行 `fleet workspace --respawn-dead` |
| 原生后台未就绪 | 按 CLI 提示 `agent resume <id> --no-open`，就绪后重开前台 |

异步 managed 路径自动处理只读 consultation，不接受行动 request；资金、迁移、部署应走明确授权的正式任务。external→managed 的咨询可自动答复回原 inbox；managed→external 的人工答复不会自动启动请求方模型。异常 Run 先按[恢复指南](codex-agent-entry.md#故障后恢复接单)核对，不因未知结果自动重发；此协议不承诺 AGY 原生前台或任意工具副作用可回滚。

## 历史迁入证据

2026 年 10 月 Rhythm 和 Pay 的迁移使用 `886ba7f` / schema v5，保留原 thread。迁移时的只读咨询、完整答复与自动续办见[交付](../reports/validation/2026-10-03-rhythm-pay-managed/DELIVERY.md)、[独立核查](../reports/validation/2026-10-03-rhythm-pay-managed/evidence/independent-review.json)及[当批实录](rhythm-pay-managed-handoff.md)。此前独立身份验证见[历史交付](../reports/validation/2026-10-03-managed-collaboration/DELIVERY.md)。这些记录不代表当前部署版本，实际宿主基线见[发布流水](../reports/RELEASE-HISTORY.md)。
