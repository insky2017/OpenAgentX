# 发布与动态领域注册：独立隔离验收

- 最终候选06独立验收通过：完整发布/故障回滚、大库压缩恢复、在线Worker压缩均为真实隔离流程。
- 双环境门禁16项均有真实exit0：12项基于相同输入/工件复用03，4项在最终测试树重跑，发布测试每个umask42项。
- 动态注册、真实HTTPS移动/桌面浏览器、常驻orchestrator动态发现、首次原生会话按相同CLI/Web字节复用候选03证据。
- 新证据留存私有batch/v；V未部署、未写正式数据库、未重启正式服务。正式只读check与保护快照由根代理另行交付。

## 工件与测试源码

候选目录 `/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/candidate06`。工件源码 `0676c2bf3dda3e45ae7aedb206af1ea2b1568ffb` / tree `974d18cf877bfe87eab2fa342d3e0fe76e3f2912`；测试源码 `6a37d4ad26531cec5aa7cef96c1baa493e4e508c` / tree `e5c2fd60fd337912981b953bf1e886a16eba9748`。二者只差两个validation脚本，产品输入diff为0。相对候选03，Go/Web全部输入diff为0，CLI/Web/只读verifier等10文件SHA相同。精确证明见私有 `final-candidate06-verification.json`。

| 工件 | SHA-256 |
| --- | --- |
| manifest.json | `7d6da175780a6413b0f36c13a38e9aac7862032b09924c0f66ebb00fadde65c2` |
| openagentx | `8ab476a3914fe491e734e85e35b7cdfbfb7207972360d84d991944fd500f64ac` |
| oax-rollout | `f5f591cc10b68343122879baa11f78890d64121f1390f1e53a926e3bd6997b47` |
| Web app.js | `729eac7bbc57855d3cb43a75792e792403c8d6877baab57aaffea431af87c226` |

## 门禁与最终真实流程

| 命令组 | umask0002 / 0077退出码 | 证据使用 |
| --- | --- | --- |
| go-test | 0 / 0 | 候选03实跑，输入与工件同一证明复用 |
| go-vet | 0 / 0 | 候选03实跑，输入与工件同一证明复用 |
| release | 0 / 0 | 候选06测试树实际执行 |
| web-test | 0 / 0 | 候选03实跑，输入与工件同一证明复用 |
| web-build | 0 / 0 | 候选03实跑，输入与工件同一证明复用 |
| oaxops | 0 / 0 | 候选03实跑，输入与工件同一证明复用 |
| oax-rollout | 0 / 0 | 候选06测试树实际执行 |
| oaxctl | 0 / 0 | 候选03实跑，输入与工件同一证明复用 |

最终流程目录：`v/final-rollout07`、`v/final-compact07`、`v/final-compact-live04`；双发布门禁 `v/final-matrix06`。已复用门禁 `v/final-matrix03`，动态流程 `v/final-dynamic03`。每项argv、时间、超时和stdout/stderr SHA见summary及私有原始记录。

私有既有安装权限用例实际设置CLI/rollout/verifier0775、Web目录0775/文件0664，共同祖先0700；13个目标权限已记录，所有文件SHA保持，候选包未改变。完整check→busy拒绝→web-only→历史回滚→旧到新apply→新到新daemon-only→两次历史回滚→坏候选自动恢复→后续真实任务均通过。

新到新daemon-only：Worker PID `2354639` 保持，instance `worker-91f63d2d-7108-4c80-86a9-8ff997c26dd4`、generation `2` 保持；daemon PID `2351491`→`2358815`。升级后正式网络binding revision `2` / policy `2`，applied generation `2`。Journal正式test/publish事件独立核对。

大库由 `1254543360` 字节降至 `47558656` 字节，journal `3178534`→`112094`，最大水位 `3245809`→`3245809`；16业务表及非heartbeat内容保持。在线Worker压缩generation `1`→`2`，原thread与既有Task/Run不变，后续真实Task成功，离线域未启动。

## 真实依赖与边界

真实 CLI/HTTPS daemon/Worker/SQLite/Control API/Task/RunAttempt/Event Journal、官方 Codex 0.174.0 与工具执行均参与。仅模型上游替换为本机确定性 Responses 服务；模型配置 gpt-6-astra/high，approval_policy=never，sandbox_mode=danger-full-access。未复制正式模型认证。AGY 本批仅覆盖配置路径及既有适配器，未做真实 AGY 后端 E2E。

V 隔离验收中的 systemctl/systemd-run 被显式私有 adapter 接管：编排真实隔离进程，验证 argv、退出和进程身份；不宣称实际宿主 systemd 管理器托管。停服采用经 pidfd 与 Linux start_ticks 核验后的 SIGTERM、有界等待，不新增 SIGKILL 路径。tmux 全部独立 -L，使用 -f /dev/null 避免加载用户插件。早期夹具加载过用户 tmux 配置，其 92 次 systemctl disable tmux.service 尝试全部被 guard 以 97 拒绝，不能表述为“没有尝试”。

## 动态注册与首次原生会话

同一 HTTPS 页面和同一 daemon/orchestrator 进程中，owner 经 UDS create --start 后，桌面 1280×800 与移动 390×844 的新胶囊、摘要和就绪状态经 SSE 出现，document 导航计数均为 1。离线写保护通过。caller/viewer/operator/合法 CLI 凭据映射的 agent principal 及 TCP owner 均拒绝 403；显式坏凭据 401，不回退本地权限。

常驻 orchestrator 的真实工具运行 agent list --json，从 stdout 按摘要找到当轮随机新域，再 dispatch 首任务、ask 后续任务，父子任务链与真实结果均已核对。不是把预知 agent_id 硬编码成动态发现。原 daemon PID 1728645、orchestrator PID 1728666、thread 01a24c6b-350b-7fa1-ba1c-03426227fcfb 在完整动态链保持。

create --open、重开、Worker 重启后重开均通过真实 PTY/tmux 官方 TUI；首次 thread/name/set 持久化与 resume 验证后才发布正式 session。期间 Task/Run 与模型 POST 均零增量；随后首次正式任务在原 thread 执行真实 cat fact.txt 并取得正确结果。

## 发布、回滚与压缩口径

旧运行 daemon 不会因磁盘文件替换获得新 StopClaims 行为。旧→新 daemon-only 的 EOF/未知写失败是保留的真实兼容边界；首次升级走完整 apply。新→新 daemon-only 才检验 daemon PID 改变而 Worker PID、instance、generation 保持。Worker 交接遵循正式 offline/lease 边界，再单次启动；未正式 release 的前代不会非法继承网络证明，必须走 owner test→publish CAS 并最终 applied 当前代。

1.25 GB 测试输入来自指定上批只读备份再复制，原件 SHA-256 为 516bd9503507a8e550796c491a26e86a4e6f8b435df4fcc0731aab54c4355104。隔离 daemon 启动依法追加 6 条旧 Worker offline 事件，因此维护前水位从原件 3245803 到 3245809；这不是原件被改。16 业务表与非 heartbeat 日志按有序全行摘要核对；压缩保留水位，历史工件 rollback 不回退数据库。真正删除/vacuum 后的注入失败只从本次停服最终快照恢复，服务重新写入后不得盲盖旧库。

大库原在线名单为空，只覆盖 daemon 恢复；独立 compact-live 用一个在线官方 Codex Worker 和一个离线域，显式传原 orchestrator thread 覆盖受管 operator 主动停服窗口。原 thread/Task/Run 保持、正式 release、下一代网络 applied、后续任务成功与离线域不启动分别核对。停服窗口回执只陈述已验证归属和服务 inactive，不谎称 Runtime idle。

只读排空没有全局准入冻结；最终观察之后仍可能有新任务或前台 turn 进入。工具在破坏动作前复查并保留失败，不提供无限重试或全局无竞态承诺。

## 首次失败与复验

原始失败保留在私有 failure-ledger.json 与对应运行目录，不用复验覆盖旧结果。关键产品失败包括：空 thread 未持久化、observe/tasks 鉴权拒绝、umask 下中间备份目录权限、旧 daemon claim EOF、有效租约内替代注册、网络健康投影循环、坏候选恢复时 Runtime 退出竞态，以及正式只读 Web 权限过严。夹具失败包括：中文 PTY 提示、未初始化主 thread 的正确 ask 拒绝、canonical CLI 路径、Web 副本权限、tmux guard、长 UDS 路径、外网 HEAD 不确定性、1 秒停止等待、SQLite 连接未关闭。

既有性能检查曾在与大库并行时耗时 2.13197372 秒超过 2 秒限制；未改阈值，最终串行双完整 Go 实测通过。一次 W2 修正 loopback 后的 180 秒 workflow 超时未完全归因，后续双定向和 V 双完整 Go 均通过；保留为复发触发点，不宣称根因已修。

## 修复与剩余边界

| 首次失败 | 修复与复验 |
| --- | --- |
| 空thread无rollout，初始化后resume失败 | bbe9e33；最终动态/原生真实流程通过 |
| observe/tasks403与0002备份中间目录权限 | 2cd9fe0；最终双42与大库全链通过 |
| adapter固定1秒停服不足 | 02b48d2；pidfd/start_ticks有界SIGTERM，真实完整发布通过 |
| SQLite context提交后未close | 7679c3a、730080b；最小锁复现、最终大小compact通过 |
| 旧daemon claim EOF、网络代际未证明 | 00fbd2f、b7c7885、59ff40a；首次升级apply、后续同Worker daemon-only、正式网络CAS通过 |
| managed operator停服自锁 | 553c9b2；显式自身thread的真实在线compact通过 |
| 坏candidate恢复时Runtime退出窗口 | 0525a67；真实坏candidate恢复通过；瞬时窗口/持续未知/身份改变由确定性边界验证 |
| 正式只读既有Web/CLI有效权限拒绝 | 51fa2de、46953f0；最终13工件真实权限完整发布/回滚通过 |
| 旧网络测试依赖外网HEAD | 2bf8d64；仅测试夹具改真实loopback HEAD，最终双完整Go通过 |

宿主manager自动Restart/activating未在V真实进程adapter中覆盖；不据此宣称所有宿主服务管理器行为均已验证。首次失败完整账本与每次原始结果保留，不改写历史结论。

## 证据与清理

完整索引为私有 `v/evidence-index.json`；本目录SHA256SUMS仅包含当前静态报告/摘要与不可变私有证据。浏览器截图为 `v/final-dynamic03/evidence/browser/{desktop,mobile}-ready.png`，已人工查看；PTY证据为对应first-open/reopen/restart-reopen-pty.json。

本批已记录的独立tmux socket与supervisor PID/start_ticks均无活实例，各真实流程owned cleanup退出0；不清理、不枚举正式或批前tmux。原上批备份与本批输入副本最终SHA一致。正式保护核验和根代理临时unit纯只读check的结果以总交付报告为准。

下一步：由主代理汇总静态证据、正式只读检查和保护核验；本报告不代表正式部署。
