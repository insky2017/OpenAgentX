# Codex 原生终端直连与受控恢复

交付目标是让本机用户在专家原 thread 里直接使用官方终端。OAX 通过现有 Mailbox、Task/Run 和官方 RPC 派工，前台手工输入属于原生 thread。当前产品以 main 的 schema v7 单一架构交付；此前 v6 上线工件只作为历史归档，不再回移植构建。

## 准入与身份

- 每个受管 state 目录对应一个固定、私有的 Unix socket。不同安装实例和隔离探针有不同地址。启动时核对所有权并持有独占锁，保护已经存活的监听者。原生打开要同时核对本机 owner、登记身份、Worker 状态、Unix 对端和准确 thread，持有原有 `terminal.lock` 后执行官方 `codex resume --remote`。
- 后台客户端对原 thread 订阅一次，忙闲探测使用 `thread/read` 的 `includeTurns:false`。收到人工前台活动时保持业务 Mailbox 等待；前台与后台恰好同时开始也须分别拿到自己的 turn。在 0.173.0，`turn/start` 会把输入合并进已活跃的 turn，空队列还可能在 add 时自动启动。因此须用带提交 ID 的官方队列协议在服务端裁决。自动启动须从新 turn 的第一条用户消息核验 Run 的 client ID 和完整输入，再核验终态。对不明回执保留 uncertain。
- 旁路处理前台忙闲与 `thread/settings/updated`。模型偏好写回正式版本化接口。只有与当前 thread 对应的事件才能更新该 Agent 的状态。原生连接只使用官方 socket；故障时按 recover 的正式预览和确认流程处理，不切换其他前台协议。
- `agent recover ID` 默认预览。确认时由受控 Worker 核对同 UID、实例、generation、原 Run/thread、进程与现状，持久记录决定后释放 unresolved；历史 Task/Run 的 uncertain 终态保留。

## 验收与上线

使用独立当前 schema 目录和官方 app-server，真实 PTY 验证原生打开、模型同步和旁路忙闲。并发验收须证明人工输入与 Worker 指令拥有独立回执和原始 turn。重建验收要读回固定 endpoint、新进程与同一 thread；恢复须覆盖忙时拒绝、确认、重复确认与历史账本。检查发布门禁及正式认证边界。

正式环境先取得安装、进程、六域 thread/pane 和队列基线。仅在目标 Worker 没有进行中业务、前台原生 turn 也空闲时，有序排空并逐一切换。保留旧工件和回退路径。总指挥的历史队列与新会话另行核验，关联记录不与既有专家业务混算。
