# 总指挥正式接入与跨仓问答验收

- 手机浏览器登录后默认进入“总指挥”，已在同一个正式 query Task 中收到 Rhythm 与 Identity 两个独立只读问询的结果。总指挥回答了登录主体与支付事件去重键的区别，浏览器重新登录后能读到原答复和来源 ID。[默认频道](evidence/final/browser-dispatch.json) · [实际答复](evidence/final/mobile-answer.png) · [浏览器读回](evidence/final/browser-readback.json)
- 九月唯一的积压任务 `task-17beccd5-0c86-4a26-b699-85294132a0e7` 在启动前经同 UID owner 的正式 Control API 以版本 1 取消。版本 2 为 canceled，投递为 superseded、attempts=0、Run=0。Journal 3044508 和 3044510 分别记录请求与完成。复验后仍为零 Run。[执行前](evidence/legacy-before.json) · [执行后](evidence/legacy-after.json)
- 总指挥沿用已登记的 `agent-orchestrator`、default 组织与 steadyflow 工作目录，拥有独立 Worker 状态目录。六域职责和行动派单规则已进入 [ROLE](../../../../agents/orchestrator/ROLE.md)。六个原业务 thread 与独立 oaxops 的 thread、pane、宿主目录连续。两批新 query 各有独立的 Codex thread。[准备](evidence/prepared.json) · [thread 对照](evidence/final/thread-isolation.json) · [同时段前](evidence/continuity-before.json) · [后](evidence/final/continuity-after.json)
- Step 3 正式验收用 v6 工件为 `195196560dc5479348f9c99556ffffe1fa32293c4944fbf9ece780e504051962`。当时的总指挥 Worker 进程读回相同 SHA，generation 36、网络已应用。总指挥实例及专用 socket 已启用用户级 systemd 自启动，用户 manager 的 Linger=yes。本批未重启主机。并行 Step 4 的滚动运行状态按其交付记录核对。[构建输入](evidence/final/source.json) · [运行限制、进程与单元](evidence/final/service.json)

## 真实问答

北京时 00:42 从全新的 390×844 Chromium 登录正式回环指挥台，在默认频道切到问答并发送。Task `task-38713b35-17a7-4ada-99ab-7d13f1f13600` 只有一个 Run `run-0b5465aa-d4ca-4039-95d4-02d0213a7502`，使用 codex-app-server / gpt-6-astra。00:50 以 `query_result_delivered` 结算。读取 Task/Run 的 46 条 Journal 事件，并在真实页面确认答复显示。[发出](evidence/final/mobile-default.png) · [终态、答复、询问与 Journal](evidence/final/verified-query.json)

| 来源 | 正式只读记录 | 结果 |
| --- | --- | --- |
| Rhythm | `55bfc13d-bf14-45fc-995a-db4532b44217`，25.5 秒 | `backend/app/service334.py:252` 按 `event_id` 查已接收事件，再比较 payload hash。 |
| Identity | `c6e84f48-29eb-42ed-96b8-767f0d1e5e59`，19.5 秒 | `deploy/authentik/configure.py:168` 为指定客户端配置用户 UUID 作为 OIDC 主体。同一用户能有多笔支付，用户标识不能用作每笔支付事件的去重键。 |
| Pay | 两次独立询问 | 首次到默认三分钟后取消，Runtime 的第二次尝试约 229 秒后失败。未取得 Pay 的源码答复。 |

Pay 的登记环境没有代理。按目标环境运行相同的无凭据 HTTPS HEAD，Pay 在 4 秒连接截止内没有响应，Rhythm 经其登记代理收到 HTTP 404。该对照说明模型入口线路差异，无法从 HTTP 结果推断 Pay 支付协议。在原 Task 中以版本 2 补充问题，接受 Identity 的主体语义与已取得的 Rhythm 去重键。总指挥交回答复时 Pay 重试仍在途，之后独立终止，socket 读回 0 个活动连接。总指挥没有派发行动任务。[补充消息与网络对照](evidence/final/supplement.json) · [四次询问最终审计](evidence/final/ask-final-states.json) · [独立源码核对](evidence/final/independent-source-readback.json)

## 本机调度与只读服务

- `openagentx dispatch AGENT TEXT --intent mutation --key KEY --parent TASK` 向登记 Agent 派发持久工作。未指定 intent 时默认 query。派单前输出幂等键。相同键与内容得到同一 Task，不同内容拒绝。隔离 v6 使用不同目标验证父子任务关联、CAS 冲突、真实队列取消以及 wait 超时保留任务。生产 wait 读回了成功的模型终态。[隔离 CLI](evidence/final/isolated-cli.json) · [CLI 验证程序](fixtures/isolated-cli.py)
- `openagentx task show|wait AGENT TASK` 返回控制面脱敏快照，`task cancel AGENT TASK --expected-version N` 明确绑定目标与版本。已启用的 Fleet 身份通过安装绑定的正式本机会话读取状态，旧的 prepare 收据不再掩盖已上线 Worker。[首次显示](evidence/stale-status.json) · [修正读回](evidence/live-status.json)
- 只有总指挥 Worker 选用 socket 传输。服务使用 0600 Unix socket，两端校验内核提供的同 UID 身份，服务端核对 daemon 安装 ID，只接受六个已登记专家的文本问题，来源固定为 orchestrator。正文上限 64 KiB、最长十分钟，最多并行八个连接。每个请求继续运行 Step 2 的完整 ROLE/配置核验、私有文件隔离预检、只读命名权限与审计。客户端断开会取消运行。隔离验收拒绝自定义 argv、环境、文件、来源、超时时限和非专家目标，读取随机样本成功。单独用相同 prepare/invoke 执行无模型探针，确认私有 canary 不可读，追加写确实收到 EROFS（errno 30）。[真实连接、取消与模型读](evidence/isolated-service.json) · [系统写拒](evidence/service-sandbox-probe.log) · [原 Worker 对照](evidence/worker-sandbox-probe.log)

## 首次失败与验收范围

- 第一次正式 Web query 的两次 ask 因 Worker 标签 `unprivileged_userns` 下的 bwrap 能力检查被拒。核对了模型轮已用的权限、Worker 的 PrivateTmp/NoNewPrivileges 与同秒内核审计。此次返回的 Task 状态虽为 succeeded，总指挥明确报告未取得代码事实，未计作跨仓通过。正式专用入口保留了 Worker 的两个原限制、主机 AppArmor 配置和 Step 2 内核写拒。[首次完整答复](evidence/first-answer.txt) · [现场证据](evidence/failed-nested-ask.json)
- 隔离 CLI 夹具第一次启动缺少 web/dist，补最小 web 目录后重建隔离实例。正式 Worker 刚暂停后的一次 resume 等待上线超时。确认没有未执行 Task 后显式启用该用户实例，再由正式 resume 核实 generation 36 与网络。回读浏览器时，最初的两个验收客户端调用失败，修正为在已登录页面执行同源 fetch 并确认页面中的来源 ID；没有重发业务请求。[夹具](evidence/isolated-first-start.log) · [暂停与恢复](evidence/pause-resume-observation.json) · [API 客户端首次](evidence/final/browser-readback-client-first.json) · [fetch 夹具首次](evidence/final/browser-readback-fetch-first.json)
- 生产验证针对本机正式 daemon 与手机尺寸的浏览器。公网端登录后的新跨仓派单、支付渠道实单、数据库实付验证和整机重启不在此记录。并行 Step 4 已按其范围滚动部分业务 Worker，两端快照中 Identity Worker 的实例变化不能归为全程不变。冻结 ADR 无差异，相关 Go 包测试通过。[Go 结果](evidence/go-final.log) · [文件校验](SHA256SUMS)
