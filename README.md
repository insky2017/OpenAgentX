# OpenAgentX

[术语表：角色、组件与权限](docs/GLOSSARY.md)

OpenAgentX 让用户、总指挥和领域负责人按职责协作。例如，总指挥可以向支付负责人 `pay-service` 询问付款成功后会发出哪条通知。控制中枢核验权限，将问题存入负责人的邮箱。**Worker 领取问题，交给执行底座处理，再把答复报给控制中枢。** 总指挥无需知道对方用的是 Codex、AGY 还是 CodeBuddy，也无需打开对方的终端。

## 使用入口

| 需要做什么 | 命令 | 使用指南 |
| --- | --- | --- |
| 本机服务、Agent 与终端管理 | `openagentx` | [安装与使用](docs/operations/openagentx-user-install-guide.md) |
| 手机或远程查询、派发任务 | `oaxctl` | [远程客户端](docs/operations/oaxctl.md) |
| 从已授权的外部应用指挥和接力 | `/mcp` | [内置 OAuth 与 MCP](docs/operations/mcp.md) |
| 日常确定性升级、回滚与账本维护 | `oax-deploy` | [发布与回滚](docs/operations/deploy.md) |
| 疑难诊断、异常恢复与跨重启协助 | `oaxops` / Guardian | [宿主运维](docs/operations/oaxops.md) |

在本机 OpenAgentX 工作树中直接运行以下命令即可部署当前源码，包括尚未提交的构建输入。已有完整构建包可用 `oax-deploy --from DIR`。

```bash
oax-deploy
```

工具会备份旧工件，暂停所有在线 Worker，确认旧进程和租约释放后停止控制中枢。停机安装完成后先启动中枢，再恢复原在线名单，核对进程、网络、会话和就绪状态。独立 Codex daemon 和 tmux 保持运行。详细选项、并发限制和恢复方法见[部署指南](docs/operations/deploy.md)。

本机排障先运行 `openagentx status`。交互查看各 Agent 的任务和阻塞原因用 `openagentx overview`。客户端开发参见 [HTTP 接口契约](docs/api/http-client.md)。

## 架构

从[现行架构总览](docs/ARCHITECTURE.md)阅读组件、任务、原生窗口和认证边界。[设计索引](docs/design/README.md)区分现行指南与历史图册；正式文档维护在本工程 `main`，外部阅读目录仅保留副本。

当前产品只以 `main` 的单一架构交付：CLI、daemon 与 Worker 使用当前 schema；Codex 前台直连官方 app-server，后台派单通过 Task/Run。历次安装与验收见[发布流水](docs/reports/RELEASE-HISTORY.md)。当前计划与历史方案见[计划目录](docs/plans/README.md)。

- [当前原生终端与验收入口](scripts/validation/README.md)：直连边界、发布门禁与可执行验证。
- [快速接入领域负责人](docs/operations/codex-agent-entry.md)支持 Codex、AGY、Claude Code 本机拟稿，或由 [Gemini 委托总指挥](docs/operations/mcp.md#在-gemini-中使用) 查找项目。本机确认后热注册。
- [终端总览用法](docs/operations/overview.md)：同 UID 本机免登查看状态，在 `OAX:overview` 进入已核验的现有终端。

以下设计图和旧批次报告保留其历史上下文：

- [总体架构七视图（2026 年 10 月 HTML）](docs/design/current-architecture.html) · [当时的 Markdown 与源码依据](docs/design/CURRENT_ARCHITECTURE.md)：保留当批任务流、AGY、Bridge 与会话接入实现。
- [2026-10-05 总览与接入安装验收](docs/reports/validation/2026-10-05-terminal-overview-join/DELIVERY.md)：记录当时 CLI、窗口及后台的实际切换范围。
- [测试 Agent 清理](docs/operations/agent-removal.md) · [11 身份实际清理与验收](docs/reports/validation/2026-10-05-agent-cleanup/DELIVERY.md)：预览并删除选定身份、Worker 与所属 OAX 历史，原生会话及外部目录按归属单独核对。
- [事件协作与终端方案（HTML）](docs/design/event-collaboration.html)：历史事件协作设计；当前前台直接连接官方 app-server。
- [Codex 会话接入图（2026-10-05 快照）](docs/design/codex-session-join.html)：当时的 Skill、三种会话入口与 Bridge 流程；不作为当前操作步骤。
- [同一 Agent 交接到新 thread](docs/operations/agent-new-session.md)：正式预览、版本校验、交接初始化与旧历史保留；实际工件与验收见[本批交付](docs/reports/validation/2026-10-07-session-handoff/DELIVERY.md)。
- [Rhythm / Pay 使用与恢复](docs/operations/rhythm-pay-managed-handoff.md) · [原会话切换及真实自动往返证据](docs/reports/validation/2026-10-03-rhythm-pay-managed/DELIVERY.md)。原身份已迁入；协作通过不等于收费业务完成。

HTML 可下载后在浏览器离线打开，GitHub 文件页主要用于查看源码；文件之间使用仓库相对链接。
历史图页当批更新与检查见[文档验证记录](docs/reports/validation/2026-10-03-architecture-refresh/README.md)。

逐模块测试、功能缺口、过度设计判断与 Paseo / Multica 借鉴建议见
[2026-09-23 全面评估](docs/reports/assessment/2026-09-23/README.md)。
追加的 [OpenHarness / Wake 对照研究](docs/reports/assessment/2026-09-24/README.md)
沿用上述评估边界，比较结果交付、会话找回、恢复与复杂度取舍。
随后追加的 [Orca 研究与五项目对照](docs/reports/assessment/2026-09-25/README.md)
补充并行开发工作台、执行回执与结果审阅的参考。
新增的 [FenixAgent 研究与六项目对照](docs/reports/assessment/2026-09-26/README.md)
比较企业 Agent 控制面、配置注入、会话交互和多入口执行的一致性。
进一步的 [Holon 研究与七项目对照](docs/reports/assessment/2026-09-26-holon/README.md)
聚焦长期 Domain Agent、跨 Agent 协作、等待唤醒与结果交付。
新增 [Buzz 研究与八项目对照](docs/reports/assessment/2026-09-26-buzz/README.md)，
比较人机协作工作区、Relay/执行 Harness、就绪与停止反馈，以及平台复杂度。
新增 [用户易用性评估](docs/reports/assessment/2026-12-01-usability/README.md)，按日常使用便捷性列出登录、状态诊断、帮助、文档与协作入口的优化建议。
[双模 Agent 组织与通信/显示解耦方案](docs/plans/2026-12-01-agent-organization-direction.md)说明总指挥与领域负责人分工。当前源码使用 schema v8，支持同 UID 本机免登、常驻询问与官方原生直连。已安装版本须单独核验。[执行证据、回执和交接](docs/plans/2026-12-15-reliability.md) · [认证方案](docs/plans/2026-12-01-step1-auth.md) · [首次上线记录](docs/reports/validation/2026-12-01-step1-auth/DELIVERY.md) · [当前宿主基线](docs/reports/RELEASE-HISTORY.md)

`openagentx ask <在线领域ID> "具体问题"` 向目标常驻主会话提交 query 任务并同步等待，忙时排队；离线、暂停或排空时拒绝。只读为提示词软约束。超时仅撤销仍 queued 的任务，已运行任务用回执 task_id 继续查询。该常驻询问已包含在宿主 `a366f2d` 基线中。[常驻询问契约与演进记录](docs/plans/2026-12-04-resident-ask.md) · [原独立执行版历史验收](docs/reports/validation/2026-12-02-step2-ask/RELEASE.md)

手机指挥台默认进入在线的总指挥。总指挥用 `openagentx ask` 向专家查事实，用 `openagentx dispatch` 派发正式任务。交互终端中的本机 owner 具备 `console.control` 且目标配置为本机受管 Codex 时，`openagentx agent open <id>` 默认直连原生窗口；缺窗通过预检后只创建目标窗口，已有原生窗口则安全跳转。`--native` 显式选择原生窗口，`--web` 选择浏览器；脚本及非 Codex 默认行为不变。`/quit` 返回 shell，`openagentx agent recover <id>` 可预览异常执行。[原生入口](docs/operations/codex-agent-entry.md) · [总指挥实测](docs/reports/validation/2026-12-03-step3-orchestrator/DELIVERY.md) · [统一版本与上线验收](docs/reports/validation/2026-12-03-unified-runtime/DELIVERY.md)

版本说明：上述交互式默认原生入口、缺窗创建及 `--web`，以及下方新增指挥台体验，属于 `be63f6c` 候选。截至 2026-12-06 本批验收尚未部署；实际安装版本见[发布流水](docs/reports/RELEASE-HISTORY.md)，源码验收见[本批交付](docs/reports/validation/2026-12-06-engineering-ux/DELIVERY.md)。

业务寻址只使用逻辑 `agent_id`。终端、pane、键盘注入和生命周期 Hook 不属于 OpenAgentX 控制面。

## 构建

```bash
go test ./...
go test -race ./...
go vet ./...
go build -o bin/openagentx ./cmd/openagentx
cd web && npm ci --no-audit --no-fund && npm run build
```

正式 Agent 示例位于 `agents/`。测试专用的两个 fake 身份与 verification-runner 位于 [testdata/agents](testdata/agents)。

将二进制安装到 `~/.local/bin/openagentx`、运行配置和状态放到
`~/.openagentx`，并通过用户级 systemd 启动的步骤见
[用户级安装与启动指南](docs/operations/openagentx-user-install-guide.md)。

## 首次初始化

daemon 启动前，必须通过本机交互式 CLI 创建首个 owner 和默认 Organization。密码使用隐藏输入，不支持默认密码、命令行密码参数或 Web 自助注册：

```bash
./bin/openagentx init --db data/openagentx.db
```

随后由 owner 应用逻辑 Agent 身份。`identity.yaml` 只描述稳定的 Agent Principal、AgentIdentity 和 AgentProfile；Worker 进程配置仍单独保存在 `agent.yaml`：

```bash
./bin/openagentx agent apply \
  --db data/openagentx.db \
  --file agents/quote-service/identity.yaml
```

相同定义重复 apply 是无事件的幂等操作；定义与现有身份不一致时明确失败。

## 忘记初始管理员密码

用安装 OpenAgentX 的系统账号在主机独立前台终端执行 `openagentx user reset-password`。自定义数据库加 `--db PATH`。核对路径和账号，按提示输入 `reset <用户名>`，再隐藏输入两次至少 12 个字符的新密码。只处理当前版本已有库，不迁移、不重启。

该账号的 Web 会话、CLI 令牌和 MCP 应用授权同时失效，其他账号不变。请保存新密码，重新登录指挥台，并按需重新授权 MCP 应用。

## 动态领域负责人

首次执行 `python3 scripts/oax-skill.py install --scope user --all-hosts`，安装本机技能与 `oax-join` 命令。用 Codex 的 `$oax-join` 或 AGY、Claude Code 的 `/oax-join` 让当前会话拟定职责。也可以从 Gemini 向总指挥提出接入请求。新会话经本机 owner 确认后自动注册、启动并核对目录。

**保留已有 Codex 会话**时，本机确认草案后会得到 `local_prepared`。等原会话空闲，用初始管理员登录指挥台，在 **待办 → 负责人接入 → 检查交接条件** 核对原会话，点击 **确认交接并启动**。也可在独立终端用 `openagentx agent handoff <id> --check --json` 预检。[交接步骤和失败恢复](docs/operations/codex-agent-entry.md#保留原会话并启用后台)

`openagentx agent list --json` 是当前负责人目录，返回 `{ "agents": [...] }`；每项包含身份、readiness、职责摘要 `summary`、登记工作区 `workspace_root` 和能力 `capabilities`。总指挥按实时目录选负责人，常见六域表只是参考；查事实用 `ask`，已授权行动用 `dispatch`。

本机 human owner 可以通过正式控制面热注册新负责人，无需重启 daemon 或既有 Worker。下例由 owner 执行，职责和路径应先经用户确认：

```bash
openagentx agent create --id research --name 研究负责人 \
  --workspace /home/sky/work/research --mkdir \
  --role '负责研究与资料核验' --summary '研究与资料核验' \
  --runtime codex --model gpt-6.2-astra --capabilities research --start --json
openagentx agent list --json
```

`--name` 可省略，默认使用 ID；`--role-file` 可替代 `--role`。配置与身份文件写入 OpenAgentX 私有目录，`--mkdir` 只在需要时建立指定工作区；`--start` 仅启动目标后台。交互终端下传 `--open` 会启动后台并打开原生窗口；尚无主 thread 时，经正式权限、代际及会话发布校验初始化空 thread，不启动模型轮次或业务任务。相同定义可幂等重放，冲突不能覆盖既有身份。注册成功、后台就绪与前台打开分别核验。

新负责人经 SSE 出现在已经打开的手机和桌面指挥台，空频道展示职责摘要，保留原排序规则、所选频道、URL 和草稿。owner / operator 按原权限向已就绪新频道派单，caller 仅可向总指挥派单和追问，viewer 只读。Web 只允许初始管理员交接本机已确认的原会话，不能提交新定义或代替本机确认草案。实际安装状态以发布流水为准。

## Worker

每个 Worker 绑定一个 `agent_id`，在工作区所在的主机上常驻。Worker 通过本机 Unix Socket 或远程 mTLS HTTPS 向控制中枢领取消息。不同执行底座的调用方式由 Worker 内的[适配器](docs/ARCHITECTURE.md#执行与显示)处理。

下面为行情负责人配置 AGY 执行底座。

```yaml
version: 1
agent_id: quote-service
transport: unix
unix_socket: run/openagentx.sock
capabilities:
  - quote-service-development
runtime_backends:
  - backend_id: primary
    adapter_id: agy-batch
    options:
      binary: agy
```

启动常驻 Worker：

```bash
./bin/openagentx worker run --config agents/quote-service/agent.yaml
```

Worker 完成一个 Task 后释放当前 RunAttempt，继续等待 Mailbox 中的下一项工作。取消、审批和补充消息通过控制面持久化，不依赖 Worker 所在主机的终端布局。

AGY 有两种调用方式。`--runtime agy` 保留逐轮批处理和进程信号取消。`--runtime agy-acp` 使用官方 ACP，可恢复已绑定的会话、响应单次工具审批和发送原生取消。两者的运行中补充都排在下一轮。配置和切换步骤见 [AGY 使用指南](docs/operations/agy-daily-workflow.md)。

Console 用 `/approve`、`/reject` 处理待审批事项，用 `/accept`、`/result-reject` 验收结果。单次 Task 的 `execution` 覆盖和 `approval_policy` 仍不支持。

## Fleet 与 Agent 终端

Codex Agent 新建的 pane 0 默认打开受管原生 TUI，可以直接输入任务、查看过程和继续对话；后台 Worker 独立运行。`fleet up` 先启动 Worker、等待 Codex 后台就绪，再打开前台。`--console` 显式选择状态 Console；AGY 等尚无原生前台适配的 Runtime 仍显示 Console，并标出能力边界。现有活 pane 保持原样。

跨领域核对代码或接口时使用 `openagentx ask <agent-id> "问题"`。已有异步消息仍由 `collaborate` / `external` 接收和续办。[同步询问 Skill](skills/oax-ask/SKILL.md) · [托管消息指南](docs/operations/managed-collaboration.md)

Fleet 清单显式列出受管 Agent，不扫描目录推断启动对象：

```yaml
version: 1
session: OAX
agents:
  - agent_id: quote-service
    worker_config: /home/<user>/.openagentx/workers/quote-service.yaml
    enabled: true
```

Linux 上与 daemon 同一 UID 的用户通过本机控制 socket 直接使用 Fleet，可运行 `openagentx status` 核对 owner 身份。显式指定 `--credentials` 时使用该文件中的 CLI Token。Fleet 不读取 Owner 密码，也不直接修改数据库；可选 `identity_file` 只用于核对控制面中已经存在的 Agent。缺少 manifest 时，TTY 会从完整分页的正式 Agent 列表明确多选；非 TTY 必须重复提供 `--agent`。每个 Agent 必须已有 canonical Worker 配置，或用 `--worker-config agent-id=/absolute/source.yaml` 明确导入，Fleet 不生成样例 Runtime 配置：

```bash
openagentx status
openagentx fleet init --agent quote-service \
  --worker-config quote-service=/absolute/source/quote-service.yaml
openagentx fleet workspace
openagentx fleet up
openagentx fleet status
```

默认 Worker 宿主是用户级 systemd。将 `deploy/systemd/user/openagentx-worker@.service` 安装为 `~/.config/systemd/user/openagentx-worker@.service`；它实际执行 `%h/.local/bin/openagentx worker run --config %h/.openagentx/workers/%i.yaml`。Worker unit 只 `Wants` daemon，重启 daemon 不会通过 systemd 依赖强停 Worker。新版 daemon 停机前结束尚未提交的空轮询，Worker 可在有效租约内重连；旧运行工件、未知写结果或失租仍可能使 Worker 安全退出，日常升级按[部署指南](docs/operations/deploy.md)先停 Worker 再停中枢。`fleet up` 在任何 tmux 或 start 副作用前验证 canonical 二进制，并读取已加载 unit 的实际 `ExecStart`、`WorkingDirectory` 和 `EnvironmentFiles`，要求它们精确指向用户 home 与已验证的 canonical 配置；所有 systemctl 调用都使用 `--user`。总指挥的询问使用同一控制面和目标常驻 Worker，不再安装旁路 ask 单元。

```bash
install -m 0644 deploy/systemd/user/openagentx-worker@.service \
  ~/.config/systemd/user/openagentx-worker@.service
systemctl --user daemon-reload
openagentx fleet up
```

协调器只创建缺失的具名 window 并保留额外或已移除的 window；受管目标缺少 pane `0`、名称/marker 冲突或未知程序占用目标名会在变更前失败。额外 pane `1+` 和无关 unmanaged window 会原样保留。compatible managed pane `0` 退出后保留为 dead，可用 `openagentx fleet workspace --respawn-dead` 或 `fleet up` 恢复；live pane、pane `1+`、unmanaged/orphaned window 不被替换。协调器不删除、重排或覆盖现场，也不使用 `send-keys`、`paste-buffer` 或 `capture-pane`。tmux 不是 Worker 宿主或权威身份，关闭前台、window、session 或 SSH 不影响 user-systemd Worker。

`openagentx console` 在 TTY 中启动全屏主菜单，可登录/替换登录、退出登录、选择 Normal 或 Diagnostic Attach。主菜单可在 tmux 外运行；Attach 按逻辑 `agent_id` 跟随当前 generation，展示安全投影后的状态和实时事件，并通过正式 Control API 执行 dispatch、steer、cancel 与 approval：

```bash
openagentx console attach --agent quote-service
openagentx console attach --agent quote-service --diagnostic
```

全屏 Attach 是以当前关注 Task 为中心的工作台，包含状态栏、可滚动且有界的 Timeline、固定输入区以及
`/status`、`/tasks`、`/help` overlay。`/dispatch <content>` 成功后自动关注新 Task；随后可直接用
`/steer <content>` 或 `/cancel`，不需要手工抄写 Task ID/version。`/status` 展示完整 Task、RunAttempt、
Worker/generation、Task outcome 和 Runtime reply；`PgUp`、`PgDown`、`Home`、`End` 浏览 Timeline。
`/diagnostic` 与 `/normal` 在同一 pane 内切换授权视图。所有写操作只调用 authenticated Control API，
断线时禁用且不排队；`/foreground` 只返回规划中提示，`/quit` 只退出 Console，不停止 Worker。

`queued`、`task.created` 或 `dispatch succeeded` 只表示控制面已创建任务。只有后续 claimed/running、
RunAttempt、safe output 和 terminal outcome/reply 才能证明执行进展；`uncertain` 不会伪装成成功。
Attach 无论是否显式提供 `--agent`，都必须从 `OAX` session 的 pane `0` 执行严格 preflight。Agent 依次
来自显式 `--agent`、当前 compatible managed window、经认证控制面 selector，并在任何绑定前由完整分页
Agent list 验证。非 TTY Attach 固定返回 code `2` 且无副作用；自动化读取状态应使用 Observe API，
不存在 `--once` 或 JSON fallback。默认 profile 下无需重复指定 DB、socket 或 credential 路径。

普通停止是持久化 graceful drain-and-stop：先为全部在线目标提交停止意图，再持续显示 Agent、当前 RunAttempt、draining、elapsed、最近状态和“不会领取新任务”，直到全部 offline；终端中断只结束观察，不撤销意图。Worker 停止领取新工作，等待活动 RunAttempt 自然完成，idle 后释放 lease 并正常退出。强制停止是独立危险路径，必须显式确认且不显示为 graceful：

```bash
openagentx fleet down
openagentx fleet force-stop --confirm-force-stop --confirm-active-run-uncertain
```

`Foreground Takeover（规划中，暂不可用）` 仅作为禁用提示；当前实现不会把 Worker 切换到 Runtime TTY。

## 指挥台

登录后直接进入在线总指挥或首个就绪专家的对话。顶部可切频道、查历史和待办；owner/operator 可发送和控制任务，caller 仅可向总指挥派单、追问及补充，不能审批、停止或验收，viewer 全程只读。每个频道的草稿在当前标签页刷新后可恢复；断网期间仅保留草稿，恢复后由用户发送。指挥台沿用 HTTPS、RBAC、CSRF、SSE 与 PWA 安装，静态资源由 `web/dist` 构建。[移动端和桌面使用实测](docs/reports/validation/2026-12-02-mobile-command/DELIVERY.md)

对话先显示最近 4 条，可加载更早记录；切回看过的频道先显示内存缓存，再同步更新。执行步骤展开时加载，退出登录会清空对话缓存。[载入与事件接口](docs/api/http-client.md#观察接口) · [离线账本维护](docs/operations/journal-maintenance.md)。这些是当前源码能力，正式安装版本以部署记录为准。

候选版频道按总指挥、待办、在线、离线排序；跨仓询问显示实际问题，完整内容可在“原文与复制”查看。问答/执行按账号和频道记忆，总指挥首次默认问答；其他频道新完成的任务以蓝点和页面标题提示，切入后清除，蓝点与待办数字角标分别显示。[候选验收与适用版本](docs/reports/validation/2026-12-06-engineering-ux/DELIVERY.md)

## 数据与发布

daemon 可初始化空库。已有 v7 安装须先完成[停机备份与显式迁移](docs/operations/deploy.md#从-schema-v7-升级到-v8)，不能用启动或 `schema verify` 自动升级。发布前运行以下检查。

```bash
./scripts/check-legacy-control-paths.sh --release
```

ADR-001 的分阶段实机验收入口见 [ADR-001 测试计划](docs/plans/archive/2026-08-30-openagentx-adr-001-test-plan.md)。测试按 T01-T10 顺序执行，失败关卡修复并重测后才能继续。
