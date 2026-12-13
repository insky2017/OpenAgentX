# OpenAgentX 历史发布流水

以下逐批保留 2026-12-03 仓库基线中的交付、当时的执行约定和未决项。当前规则见[仓库指南](../../AGENTS.md)。

## 4090 领域负责人快速接入（2026-12-13）

`d496ee3` 的本机技能、命令与总指挥说明已生效。通过现有控制面热注册卢麒元研究 `luqiyuan`，正式查询成功。七个负责人在线，Quote 仍离线，中枢与既有 Worker 未重启。[验收记录](validation/2026-12-13-onboarding/DELIVERY.md)

## 4090 全量部署与 MCP 直连（2026-12-12 22:35）

`oax-deploy` 从主线 `0d872da` 构建并完成整批停启。CLI、中枢及原在线六个 Worker 均为 `6e0775a3…`，Web 为 `729eac7b…`。六个会话及共享 Codex daemon 保留，Quote 维持离线。已启用 MCP 直连，自动路由关闭。Gemini 账号授权待实测。详见[部署验收](validation/2026-12-12-oax-deploy/DELIVERY.md)。

## 4090 的 Codex 远控隔离（2026-12-12）

在生产基线 `a366f2d` 上单独部署 `001009f`，主线对应 `b559ca2`。CLI 和六个 Worker 的 SHA-256 更新为 `04a4ceb3…`，控制中枢沿用原进程。六个 Worker 保留各自的主会话，独立 daemon 提供远控。完整哈希、会话恢复实测及回退路径见[交付记录](validation/2026-12-12-codex-remote-isolation/DELIVERY.md)。

## 宿主运行基线核对（2026-12-06）

- 当前宿主产品来源为 `a366f2df1510175ad978d009007a2bfa3f6d6e4c`（原交付提交 `e53f73a`），安装 CLI SHA-256 `9a8994b0e3111595a0f3d3aa993c6aef5a1cc46a2882c6430b5e45f10b8096f3`；与[当批候选记录](validation/2026-12-04-ask-ux4-confluence/DELIVERY.md)一致。历史记录中的“未部署”保留其当时事实，不回写。
- 正式 Web `assets/app.js` 为 `c0dc8b55a68baf85e76d1289e852651bef0fcb6b70435d6f37d02f69e6b6ca70`；已安装 Guardian 来源 `2f5b87ea5cc76e0df100b9310d55a6d4bd7d29d9`，SHA-256 `14526273e3a9014e4006190a46a4f73ad4d10d2786b9f433196f0acfb0149595`。
- 正式库为 schema v7。控制中枢与总指挥、Identity、Voice、Rhythm、Pay、OpenAgentX 六个 Worker 在线，Quote 保持离线。此次只读快照直接核对了安装文件、OpenAgentX Worker 运行文件及七个在线服务的 PID/InvocationID；其他六个进程的 `/proc/<pid>/exe` 受内核访问限制，进程工件一致性沿用用户已确认的上线验收，未将安装件哈希冒充为本轮逐进程读取结果。
- 本次工程收尾与 UX 候选仅在隔离目录构建，**未安装、未切换、未重启正式服务**；现网基线与新候选分别列于[本批交付](validation/2026-12-06-engineering-ux/DELIVERY.md)。原始只读快照保存在 `~/.local/state/openagentx/validation/2026-12-06-engineering-ux/before.json`。

## 交付分支与文档归属（2026-10-04 用户确认）

- 正式交付以本 Git 工程的 `main` 为准；`codex/agy-workflow` 等分支用于开发，不能把仅推送开发分支当成已合入主分支。本轮用户已明确授权将现有开发成果合入并推送 `main`。
- 架构与流程 HTML 的正式来源放在 `docs/design/`，由[文档目录](../design/README.md)和仓库 README 导航。外部阅读目录只保存副本，不作为独立文档源；修改生成源后同步工程输出与阅读副本。
- 合入 Git 不等于重新安装或部署；当前运行工件来源仍按当批 DELIVERY 与实际工件核验记录，不随文档提交号改写。

## 当前实施约定（2026-10-03）

- **2026-12-03 统一发布**　本机发布工件从 `main` 产品提交 `b71803e` 构建，SHA-256 `5c086066…`。正式库为 schema v7，Codex 前台使用官方直连。每次滚动切换用 `scripts/validation/verify_agent_readiness.py` 核对预期在线名单、CLI 与 attach 就绪投影。原 thread/pane、实际进程和安装 SHA 以[本批部署记录](validation/2026-12-03-unified-runtime/DELIVERY.md)为准。

- **2026-12-03 总指挥与原生直连**　总指挥已常驻，手机端默认选择它，Identity 与 Rhythm 的跨仓源码问答已读回。正式 v6 CLI 为 `15e65135…`，daemon 仍为 `ba9f0b6f…`。Worker、前台及当前操作者的实际切换状态分别见[逐域记录](validation/2026-12-03-native-direct/DELIVERY.md)与[总指挥交付](validation/2026-12-03-step3-orchestrator/DELIVERY.md)。

- **2026-12-02 Web 对话指挥台已上线**　`4bb290a` 合入移动优先的专家频道与对话流。正式静态目录已切换，公网及回环 Chromium 已核对实际资源与匿名 401。交互验收使用隔离 v6 daemon，线上 daemon 与五个 Worker 保持原进程。[交付与实机证据](validation/2026-12-02-mobile-command/DELIVERY.md)

- **2026-12-02 Step 2 已上线**　正式 v6 CLI `3c0501a6…` 提供 `openagentx ask`。Ubuntu 专用 bwrap 策略已加载，离线 Quote 的双并发源码问答、隔离忙碌 Worker 与 OS 写拒均已核验。daemon 和五个在运行 Worker 继续运行 Step 1 工件 `ba9f0b6f…`。六个 thread、现场八个受管 pane 及业务账本逐项一致。[本批交付](validation/2026-12-02-step2-ask/RELEASE.md) · [前次探测与 status 修正](validation/2026-12-02-step2-ask/DELIVERY.md)

- **2026-12-01 Step 1 已上线**　同 UID 私有 UDS 免登录。远程会话 336h、剩余不足 288h 时前台续期。正式库 schema v6，CLI、daemon 与五个在运行 Worker 均为 `ba9f0b6f…`，原 thread/pane 已核对。Pay 与 Rhythm 的 managed 绑定已换发至 generation 4。[上线、验收与可复现构建](validation/2026-12-01-step1-auth/DELIVERY.md)

- **2026-12-01 本机状态诊断**　正式 CLI 在原 schema v6 基线上加入 `00a7180` 的 Worker 状态指引和登录临期提醒，已安装 SHA-256 为 `06037904576d912cdd34aad825d77ccb994e049c99d61489f371a2a0ac81551e`。安装前后控制面和五个在运行的 Worker 进程身份一致。新会话协议仍待部署。[状态命令与安装核验](validation/2026-12-01-cli-status/DELIVERY.md#第二批审核修正)

- **2026-10-13 原生 pane 身份标题修复**：六域顶栏已更新为 `OAX · <agentID> · Codex 原生终端`，Fleet 创建及原生重开入口统一。仅安装 `5e82727` 基线加标题补丁的 CLI（SHA `b21551dde2d8b1f68e570392c6baff552cff8ab4b6fbba15bf7bbe85fcdc58da`），不含未部署的新会话功能；七服务、六 thread/pane 及普通窗口保持，无重启。见[本批交付](validation/2026-10-13-pane-agent-label/DELIVERY.md)。

- **2026-10-07 新会话交接源码交付（未部署）**：产品 `e644511` 新增 `agent new-session`，默认只读预览，显式原 thread/版本及交接资料初始化新 thread，成功后原子发布活动会话与 managed 协作上下文；身份、职责、目录、模型、peer 和旧历史保留。隔离真实 Codex/原生 PTY 共 6 Run 验证预览/busy/幂等/旧 view 拒绝、nonce 继承、协作及 Worker 重启后继续新 thread，已通过；全仓 Go 检查通过。工件 SHA `d3dd1a32311badf5f053fdee2305c49bb84f6cd4138a01fa7810e9cedac241a1` 未安装，不因合入源码切换业务 thread；schema v7 只在隔离环境验证。Overview 用户已确认是多 pane，并非退出，本批不改。详见[交付与边界](validation/2026-10-07-session-handoff/DELIVERY.md)和[操作入口](../operations/agent-new-session.md)。

- **2026-10-07 OpenAgentX 长会话恢复**：原会话响应 33,858,086 字节超过 32 MiB，导致 TUI resume 失败；产品 `5e82727` 将本地 RPC 响应限额提高至有限的 128 MiB。正式 CLI、OpenAgentX Worker 和原 `%11` 已切换到 SHA `4c448f6e7cdf94ccc4ad1c0c6e5de61ee4a4c3f86d70affa12dda009d5166f39`，原 thread/pane 与模型保持，真实 query Task/Run 及 TUI 回复通过。daemon 和其他五域进程仍保留上一批工件，不宣称全部升级。旧失败 Task 未重放；参见[恢复证据与边界](../design/2026-10-07-large-session-recovery.md)。

- **2026-10-08 运维与远程工具定名交付**：`oaxops` 与 `oaxctl` 已作为独立单文件入库并安装，旧入口和旧运行目录删除，无兼容包装器。宿主状态迁至 `~/.local/state/oaxops`，原 thread 和 30 个事件文件保持；原 `%64` pane 恢复到 `OAX:7:oaxops`。隔离真实 HTTPS/API 与锁/回执验证通过，未执行模型业务任务，七正式服务未重启。源码、安装、验收边界见[交付](validation/2026-10-08-oax-tools/DELIVERY.md)。

- **2026-10-07 执行时限、resume、spinner 与输入确认交付**：已安装 `c35d702` 产品工件（SHA-256 `259ffc489f5a85a369c5ab40577fbba762846b15d18cc2e7aeaed195cb833e69`），独立 docs 指挥者完成受控重启；七服务与六 Bridge 实际 SHA 一致，六域 online/healthy/ready，原 thread/window/pane 和模型偏好保持。Codex 六域 `timeout: 0s`，当前正式 Run 无总截止；31分钟真实验收及最终工件原生输入/steer、spinner 联合验收通过，mutation Task 的 uncertain 原样保留。已登记 resume 不再依赖坏的一次性接入回执，Rhythm/Pay/Quote 正式恢复已验。两态 spinner 与 TUI 消费确认修复已上线。保留取消 fallback 重建 app-server 后旧 Bridge endpoint 不刷新、需同 thread 重开 view 的既有缺口，不宣称全部取消重连已修复。详见[本批交付](validation/2026-10-07-resume-timeout/DELIVERY.md)、[计划](../plans/archive/2026-10-07-resume-timeout.md)和[指挥者交接](../operations/2026-10-07-oaxops-handoff.md)。下方模型设置部署、30分钟限制与坏 receipt 阻塞描述属于上一批历史状态，以本条新证据为准。

- **2026-10-07 受管模型设置交付**：已安装产品源码 `4774f19` 工件；daemon、六域 Worker 与原生 Bridge 已重启/重连，实际运行 SHA 与已验工件一致，六域 online/healthy/ready，原 thread 与 window/pane 保持。真实模型切换、冻结 Run、文件效果及重启持久化在隔离环境通过；正式环境按限定范围恢复后核验通过，未重放业务任务。首次部署 FAILED 保留；Rhythm 注册输入摘要不符、Pay 接入收据 JSON 无效仍会阻断通用 `agent resume`，本次经正式网络 API 恢复可接单，并未绕过注册保护。30 分钟 Run 时限未改。证据、恢复边界与残留项见[本批交付](validation/2026-10-07-native-model-settings/DELIVERY.md)；本批用户授权重启，不受旧清理批次不重启约束限制。

- **2026-10-05 测试 Agent 清理交付**：CLI 已安装 `3b6989e`，正式数据库 schema v6；11 个明确测试身份、33 Task、35 Run、67,275 条专属事件、12 个原生会话及 8 个专属目录已清理，保留六业务领域与旧 `orchestrator`，总览余 7 身份。首次整批达到 2 秒上限后完整回滚，实际副本验证后分 8 个关联组完成，没有放宽截止或改写数据库绕过正式入口。清理结束快照六域进程/thread 均不变；后续 turn 中断间隔自身域 backend/native 进程发生变化、thread 未变，原因未确认，不能将跨时段对照报告为全部连续。证据与边界见[本批交付](validation/2026-10-05-agent-cleanup/DELIVERY.md)及[实施计划](../plans/archive/2026-10-05-agent-cleanup.md)。旧 Worker 对控制面断连仍不能容错，本批未重启正式 daemon、业务 Worker、Runtime/native；后续不得据此推断重启也无损。两条混合组织历史快照、共享日志、业务目录、Git 历史报告与本批验收证据保留。此前“清理测试进程不删除证据”的通用约定，在用户本次明确选定的专属测试历史范围内按最新删除要求执行。

- **2026-10-05 终端/总览/接入短名交付**：CLI 已原子安装 `eb043ca`；`OAX:overview.0`（`@2/%2`）为只读总览，支持列表/详情/准确终端跳转。六域窗口统一 `@openagentx_managed` / `@openagentx_agent_id`，临时短名已清除；daemon、六域 Worker、原生终端及原 thread 保留旧 `886ba7f` 进程，不因 CLI 安装而重启。`$oax-join` 与旧长名共享准备实现，真实发现与准备通过；自动接管不在本批。全局协作摘要第二批。真实 E2E、首次夹具失败、安装前后持续性和独立核查见[本批交付](validation/2026-10-05-terminal-overview-join/DELIVERY.md)。下面原业务切换记录属于历史批次，不能覆盖本次 CLI 来源；安装与服务运行来源继续分别记录。

- 用户已确认事件协作 HTML 第 05 节并授权“提交相关文件，然后开始落实方案”。按[原生终端与事件协作实施、验收计划](../plans/archive/2026-10-03-managed-collaboration.md)推进：Codex Fleet pane 0 原生交互入口、managed 只读咨询到任务与结果续办、独立双 Agent 真实验收及30分钟空闲零模型执行。用户随后明确确认两业务任务已停止，授权按Pay→Rhythm迁入OAX；原Desktop仅查历史，日常执行使用OAX原生终端。不得以 Console、mock 或独立测试身份成功替代原生交互、真实模型和原业务迁移证据。

- 当前安装源码 `886ba7f` / schema v5，原Rhythm/Pay已迁入同原thread，固定`OAX:oneaxe-pay.0`、`OAX:rhythm.0`，真实只读自动咨询/答复/续办PASS；完整答复32KiB、事件/错误4KiB。见[本轮切换交付](validation/2026-10-03-rhythm-pay-managed/DELIVERY.md)及[独立核查](validation/2026-10-03-rhythm-pay-managed/evidence/independent-review.json)：三项query Task均成功且各单Run，7973字节答复原协议值一致，独立核查PASS。结论仅覆盖原业务会话只读协作，不代表支付接入或收费完成；本轮origin由正式API发起，未重复人工键盘输入和30分钟空闲矩阵。此前独立身份托管实现见[托管协作交付](validation/2026-10-03-managed-collaboration/DELIVERY.md)。新Codex Fleet pane默认原生终端，managed只读咨询自动入Task、答复后自动续办；此前隔离身份的真实验收状态以其历史报告为准，当前原业务迁入以本轮切换报告为准。原Rhythm/Pay在该历史批次保持external，本轮迁入证据单独记录。以下为此前v4原会话批次记录，见[历史交付](validation/2026-10-03-desktop-collaboration/DELIVERY.md)、[覆盖矩阵](validation/2026-10-03-desktop-collaboration/COVERAGE.md)及[执行记录](validation/2026-10-03-desktop-collaboration/EXECUTION-LOG.md)。原 Rhythm/Pay 会话已完成真实咨询、关联答复及双方 ACK，manual 往返 PASS；v4 职责目录、scope/接单检查、独立回执、已读未完成恢复与接入 Skill 已实现，正式安装消息协议6组验收 PASS（测试身份，不代表原Agent自动执行）。该v4历史批次没有证明原Agent自动执行；本轮managed协议的真实执行已由原thread工具记录、Task/Run/Journal及独立核查举证。

- 原 Desktop heartbeat 两版提示词共 8 轮、0 工具调用，自动收信及续办为 NOT_PASSED；两项自动化已暂停。禁止恢复常驻 LLM 定时轮询或以空醒冒充协作。当前Worker路径由普通程序监听、去重/合并消息，有可执行工作才启动模型，原Rhythm/Pay只读自动协作已验；原 Desktop 的事件入站入口仍未验，不得把Worker迁入通过当作Desktop自动入站已验。该历史批次保持原thread/宿主且未迁移；本轮经用户另行授权迁入Worker，仍不重启共享Desktop、不修改业务工程/资金/补发/业务部署。停止turn不等于释放writer；须按本轮正式生命周期和原thread证据验证，不删锁、不直接改数据库。持久发信、原会话执行、ACK、关联答复、协议检查和独立业务验收分别举证。追加范围见[原会话协作计划](../plans/archive/2026-10-03-external-session-collaboration.md)；`6576c55` / schema v3 的[旧交付](validation/2026-10-03-external-session/DELIVERY.md)保留历史，不再作为当前状态。

- 历史 [Codex 实施计划](../plans/archive/2026-10-02-codex-workflow-repair.md) 与 [Codex E2E](../plans/archive/2026-10-02-codex-workflow-e2e.md) 已实施主链，当批安装源码为 `6b68eeb`；精确来源、真实验收和未完成项见 [Codex 交付](validation/2026-10-02-codex-workflow/DELIVERY.md) 与 COVERAGE。已支持原生终端、持续接单、空闲 thread 迁入和默认代理；精确仅目标工具取消及未知终态一键恢复仍待补，不能报告全矩阵通过。AGY 基线保留。

- 本轮执行[AGY 工作流修复计划](../plans/archive/2026-10-02-agy-workflow-repair.md)和[端到端用例](../plans/archive/2026-10-02-agy-workflow-e2e.md)，当前交付见[落地与使用入口](validation/2026-10-02-agy-workflow/DELIVERY.md)，进度及具体证据写入[执行记录](validation/2026-10-02-agy-workflow/EXECUTION-LOG.md)。用户已授权：更新规则/文档并提交，随后直接实施、测试和安装验收；不要重复询问是否开始。
- 优先交付“添加/导入领域 Agent → 服务及网络就绪 → AGY 执行 → 正确结果/产物 → 取消/继续/返回/恢复”。Fleet、Worker/service、Token、tmux 和内部配置下沉；复用 Task/Run/Journal，不另建平台。WorkBuddy/CodeBuddy 保留，不增专项覆盖或真实模型验收。
- 真实 E2E 必须有持久强证据：实际命令/版本/时间、daemon/Worker/Runtime 日志或服务 journal、正式 API 的 Task/Run/Journal、浏览器/PTY操作记录及独立文件/进程效果核验。仅 mock、单测、结论JSON、截图或exit0不构成真实端到端通过；D/R/I证据等级分别记录。
- 原始资料保留在本机持久目录，脱敏可复核副本及带 SHA-256 的 manifest 入库到当批 `evidence/<run-id>/`，清理测试进程不删除证据。首次失败、超时及复验各自保留；报告必须链接实际文件，证据缺失不得写PASS。
- 开发优先：现有密码/凭据可用于已授权开发与验收，直接使用对应文件或受控环境，不为此重复请求授权；明文不打印或入Git。完整组织治理、远程安全、强沙箱等不阻断本机AGY主链。会造成重复执行、数据破坏、真实凭据泄漏或误报成功的问题仍做最小修复。
- 默认简体中文；实现与独立验证代理至少 `gpt-6-astra / high`。每批及时提交已验证的完整结果，持续执行已授权范围，未做的用例如实标记。用户提出“待审核方案”时只做方案，不修改产品代码。
