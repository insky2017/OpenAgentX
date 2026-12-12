# 内置 OAuth、跨入口任务指挥与独立路由

2026-12-12 · 本地源码与隔离验证。未部署，未推送，未触碰正式账户、服务、配置和业务任务。

- [实施方案](../../../plans/2026-12-12-mcp-oauth-router.md)起点为 `986988b`。第一批 `1a0166e` 交付授权、直派和读回。第二批 `27efbc4fa9dd` 增加独立路由者、自动分发和恢复。完整源码树与工件哈希见[验收摘要](summary.json)。
- [接入指引](../../../operations/mcp.md)和[路由模型配置](../../../../agents/router/README.md)分别说明授权和模型边界。MCP 默认关闭，启用后使用现有 Web 登录、SQLite 和 Command Service，保留 schema v7，新增专用表。无需 Authentik。只提供 `oax.full`。高风险审批、账号和运维留在原入口。
- 仓库使用 Go 1.22.4，评估时官方 Go SDK v1.9.1 模块声明要求 Go 1.25。本次以 Go 标准库实现 [Streamable HTTP](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports) 的无状态 JSON POST 和[授权协议](https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization)所需端点，授权码消费、续期、撤权及写入前复核均使用现有数据库。未增加外部运行服务或 Go 依赖。

## 候选实测

隔离 HTTPS 与私有 HOME 中启动真实控制中枢、SQLite 和三个常驻 Worker。Chromium 153.0.8010.12 与 Playwright 1.66.0 使用桌面和 390×844 触控视口。两个 Python MCP SDK 1.26.0 客户端协商 `2025-11-25`。使用官方 Codex CLI 0.177.3 的 app-server，领域模型和路由模型的上游分别为回环 Responses 与 Chat Completions 确定性服务。工具确实在隔离工作区执行。最终候选 30 项检查通过，耗时 111.71 秒。

| 验收项 | 核对结果 |
| --- | --- |
| 独立授权 | 未授权发现 401，浏览器拒绝、复用登录允许、移动端独立授权、刷新竞争仅一方成功。撤权期间等待和旧访问均 401，续期 400，另一应用仍可观察原任务。 |
| 跨入口 | 直派读取事实文件，另一应用读回 `RESIDENT_INQUIRY_OK` 与 `query_result_delivered`，核对 Task、Run、Mailbox 和 Journal。终态追问创建关联任务，旧版本拒绝，重放返回原编号。 |
| 副作用与终态 | 丢弃首次派单响应，同键恢复、重启隔离控制中枢并续期，文件仅有一行。Run 成功，Task 保持 `uncertain`，跨入口验收未改写执行结论。排队取消未创建 Run。运行中在工具执行前取消，先返回 `cancel_requested`，再读回 Task 和 Run 均为 `canceled`。 |
| 路由 | 直派不请求模型，咨询、歧义和重复变更均无业务派单。热加入的 loyalty 进入实时目录。两域各一单，长任务未结束时另一请求可独立选路。路由上游 503 时自动分发明确失败，直派仍可用。 |
| 中断恢复 | `TestMCPRouteRecoveryFromPartialCommit` 在首项提交后重新打开隔离 SQLite，读回首个子任务的原编号，另一项离线返回 `NOT_READY`，仅一份派单和邮箱项。另测目录版本变化、撤权、同键直派与自动路由冲突及事务回滚。该故障点用仓储重开模拟，未在正式进程制造断电。 |
| 既有入口 | Web 登录、SSE 断线恢复和离线写保护通过。caller 向 pay 派单为 403，向总指挥派单为 200。原 Web 和 CLI 的任务可从 MCP 读回。收尾前，三个 Worker 均在线且代际为 1。 |

## 回归和边界

- Go 1.22.4 全仓回归通过。43 个包执行了测试，另有 8 个包无测试。使用 `go test -p 2 -count=1 -exec "$B/iso/test-env" ./...`，B 为摘要中的私有目录。包装器仅为 SQLite 测试设置临时目录，保留原命令和退出码。测试后已移除临时短链接。复测时请让该包使用空间充足的私有短路径。定向 `-race` 的 18 个顶层测试、`go vet ./...`、`./scripts/check-legacy-control-paths.sh --release` 均退出 0。按第二批提交用 `go build -trimpath -buildvcs=false` 重建，逐字节匹配端到端工件。
- 初测更正了授权夹具的缓存指令、真实回环重定向和 Web 登录读回。模型请求改用覆盖读响应阶段的上下文总时限。首轮全仓回归受临时分区容量影响，统一改长临时路径又触发私有目录保护和 Unix 套接字长度限制。另一次清空环境丢失 UTF-8，tmux 将中文输出成下划线。最终指定 C.UTF-8，将编译目录和 SQLite 夹具移至隔离盘，使用短路径，原测试断言保持不变。
- 早期测试中断了执行中的命令，任务和运行记录均为 `uncertain`，pay 降级并出现后续排队。另一次隔离重启后总指挥心跳过期，30 秒内未接单，未确定具体原因。保留原回执，未重放这些任务。最终套件用全新任务验证工具执行前取消。没有承诺任意命令中断后无损恢复。夹具收尾向各进程组发送 TERM，两个 Worker 退出码为 1，另一个为 0，两次控制中枢进程均为 0，全部子进程已回收。
- 自动分发最多四项，须能逐行对应用户原文。多域变更逐项标注负责人。服务检查重复、目标、身份和职责版本，无法证明任意同义表述均不重复。共用约束和依赖未明确时应先咨询。没有新增独立依赖图库。
- 本次验证客户端协议、可观察执行效果与确定性模型契约。尚未使用真实外部模型评估路由质量，也没有连接 Gemini、Claude、ChatGPT 账号。此类验收需另行批准部署 HTTPS 入口，再由用户在相应应用完成授权。

## 复核

从仓库根目录按 [mcp_e2e.py](../../../../scripts/validation/mcp_e2e.py) 头部示例传入独立工件、浏览器和新证据目录，加 `--router` 执行。详细回执为本批私有目录的 `v/final/result.json`，先前各次结果见 `v/attempts.json`。在本报告目录运行 `sha256sum -c SHA256SUMS` 可核对本次静态报告。
