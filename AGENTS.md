# OpenAgentX

简体中文，摘要列要点。“待审核方案”只做方案。main 正式交付，部署核实工件。设计 HTML 与源归 [docs/design](docs/design/README.md)，变更同步输出与外部副本。

对外文档与面向用户的说明优先沿用[术语表](docs/GLOSSARY.md)，保留代码包名、CLI 子命令及协议字段，不作破坏性重命名。

2026-12-06 核对的宿主运行基线：产品 `a366f2d`（交付 `e53f73a`）、CLI SHA-256 `9a8994b0…`、Web `app.js` `c0dc8b55…`、Guardian `2f5b87e` / `14526273…`，schema v7，Codex 前台官方直连。六域在线，Quote 离线；新候选不代表已部署。切换用 `scripts/validation/verify_agent_readiness.py` 核验在线名单、CLI、attach。完整哈希及核验边界见[发布流水](docs/reports/RELEASE-HISTORY.md)。[使用](README.md) · [冻结 ADR](docs/decisions) · [计划](docs/plans) · [验收](scripts/validation/README.md)。

跨域查源码/接口用 `openagentx ask` 只读核对，留 request_id 与依据；dispatch 派单。程序监听，有事才启动模型。保留原会话，确认 writer 释放；禁删锁、定时空唤醒。

1. 约定结果、范围、非目标、证据，列相关正向流程、不变量、CAS/幂等、失败和竞态。遵循 ADR、计划和规则，按用户最新范围交付，完整 ADR 单列。
2. 先核 API、事务、外部契约、身份、部署，打通用户链路再补失败场景。首选真实 E2E，再选边界集成、脱敏黄金样例。单测仅按需覆盖复杂算法、关键状态机、安全、金额。后置无关重构。
3. 新增事项列触发条件、后果、风险和最小处置。主代理裁决修复、核实、后置或不采纳，标签不扩项。主链阻断、权限绕过、泄密、数据破坏、重复执行和误报成功必须处置，疑似严重问题先核实。
4. 每批实现一项结果并独立验证。集中修复，按影响补验、复用证据。验收通过且关键风险已处置即独立提交，留非阻断意见。
5. 实现/独立验证代理至少 gpt-6-astra / high。主代理管边界、取舍、判定与提交。自主作可逆取舍；改变目标、安全边界或未授权不可逆须确认。勿重复审计/长测，进度列结果、阻断、下一步。
6. Runtime、网络、浏览器、部署按分钟等待，仅在检查点或出错时查询。
7. 记录外部 CLI/协议实测版本、help、argv、stdin/stdout/stderr、退出码、超时、模型、推理强度、权限与 session 契约。配置以实测为限。
8. 按正式入口核验 wrapper、受控代理环境、工作目录和模型。
9. 核对命令/时间、Runtime 日志、正式 API 的 Task、RunAttempt、Event Journal、终态内容和独立文件/进程效果；涉及交互留浏览器/PTY 记录，区分 D/R/I 证据。副作用未实证保持 uncertain，禁自动重试为成功。
10. 解析 fail closed。空/畸形输出、缺终态、仅 stderr 诊断或退出码与语义冲突，保留脱敏诊断并拒报成功。
11. 部署/重启记录 commit、二进制 SHA-256、配置/schema 版本、Worker instance/generation/fencing 和服务状态，核对运行工件。
12. 验 Worker 空闲等待、无 busy-loop，完成任务后仍在线，无 tmux/pane/人工注入仍能接单。
13. 状态走正式 Control/Worker API，禁改库、造对象或手改状态绕过事务、RBAC、lease、fencing、审计。夹具限隔离测试。
14. 复合变更覆盖提交与故障回滚，断言状态表、Mailbox、RunAttempt、SessionBinding 与 Event Journal 一致。
15. 组合错误验证 token、principal、generation、lease、fencing 与归属检查的拒绝顺序。
16. 已授权凭据从指定文件或受控环境加载。密码、会话令牌、Cookie、CSRF、mTLS 私钥、完整 fencing token、代理凭据和未脱敏 Runtime 输出禁止进入命令参数、日志、报告或 Git。
17. 正式输入低副作用、可核验回收；破坏测试隔离库、端口、证书、Worker。服务变更后重启对应服务并核验。
18. 涉及 Web/PWA/移动布局，真实浏览器验证 DOM、渲染、触控、SSE/重连、认证和离线写保护。
19. 关卡报告列验收边界、未覆盖、首次失败、超时、复验、修复提交和剩余风险，区分阻断和后置触发条件。保留原始记录及路径，证据缺失禁止写 PASS。
20. 提交前核冻结 ADR 哈希/diff、变更归属及计划与报告一致。回开凭证据按第 3 条裁决，保留历史结论。
21. 工具/夹具同因连败两次即换较小等价路径，真实浏览器/Runtime 不降为静态。无替代报告受阻。
22. 长操作设超时、重试上限，检查点收敛后继续；遵守用户预算和停止要求。须用户输入或外部变化时留证并说明。
23. 暂停/停止即通知执行者，只做安全收尾，待明确恢复。收口按第 3 条列退出项，勿为清理设计重开重构。

新证据仅入库轻量 DELIVERY、结构化摘要及 SHA256SUMS。长日志、图像及原始输出存 `~/.local/state/openagentx/validation/<batch>/`，摘要列路径、哈希、结果，清理进程保留证据。历史 DELIVERY 原始结论、evidence 与 SHA256SUMS 原字节保留。新清单仅校验当批静态报告/摘要及上述目录内不可变证据快照，禁止纳入会演进的仓库源码路径；源码用 commit/tree 定位，在报告目录执行 `sha256sum -c SHA256SUMS` 必须退出 0。
