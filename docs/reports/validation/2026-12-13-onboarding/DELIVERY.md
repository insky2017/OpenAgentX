# 领域负责人快速接入与卢麒元研究上线

2026-12-13，北京时间。主线源码 `d496ee3`。安装入口见[本机接入](../../../operations/codex-agent-entry.md)和 [Gemini 操作说明](../../../operations/mcp.md#从-gemini-新增领域负责人)。

## 正式环境

- 运行 `python3 scripts/oax-skill.py install --scope user --all-hosts`。Codex 0.177.4 的 `skills/list` 通过，Claude Code 2.1.337 与 AGY 1.5.25 的独立终端输入 `/oax-j` 后均能看到技能及描述。未向这两个模型提交对话。重复安装、项目级链接、已有异源链接的写前拒绝、离线 prepare 重放和认证选项在临时目录验证。
- 总指挥从项目名和窗口线索识别主目录，排除两个旧归档。正式 CLI 派单的 Run 成功，Task 为 `uncertain / business_effect_unverified`。按原编号用 `oax-join show` 独立核实草案，逐项核对工作区、职责、能力、会话选择与实际安装内容。保留原终态，没有重发。
- 17:28 本机 owner 按已批准方案执行 `oax-join confirm`。卢麒元研究 `luqiyuan` 的新 Worker 成为 G1，使用原工作目录与独立新会话。正式只读任务返回三类资料、主目录和采集统一入口，Task 与 Run 均成功。登记摘要、职责原文哈希与运行实例匹配。任务后 Worker 空闲，CLI 和 attach 双方均可开始工作。
- 原六个在线实例、代际与线程摘要保持一致。共七个在线 Worker 使用同一 Codex daemon，Quote 仍离线。原 tmux 五个 pane 的命令与路径摘要、研究工程 Git 状态摘要一致。没有重新部署中枢或 Web。正式程序仍为上一批 `0d872da`，CLI、中枢和新增 Worker 执行文件哈希一致，配置 v1，沿用既有 schema v7。新命令、技能和总指挥职责由本机工作树直接提供。
- 正式环境使用 CLI 的 Task、Run、目录和 attach 验证。直接读取 Observe 任务详情得到 HTTP 403，未取得正式事件明细及 fencing 摘要。未接入用户个人 Gemini 网页会话，未使用其账号授权。正式只读任务由本机 CLI 派发。自动路由和 MCP 工具集未改动。

## 隔离验收

- 复用与正式 CLI 字节一致的私有工件，执行 `scripts/validation/mcp_e2e.py --onboarding`。最终 15 项通过。包含回环 HTTPS、Chromium 授权、两个官方 Python MCP SDK 客户端、真实中枢、Worker、Codex 和独立 SQLite。模型上游为确定性夹具，服务管理由隔离进程适配器执行，未操作宿主服务。
- MCP 派给总指挥后核实私有草案。覆盖多候选、软链及越界拒绝、受管线程不能确认、工作区被替换、重复确认、原连接动态发现及跨客户端派单。另一条真实 Codex 会话在原进程退出后恢复，线程 ID 与上下文标记均保持一致。核对任务、Run、事件、Mailbox 和绑定，隔离子进程已退出。
- 首次目录探测发现默认凭据路径被当成显式登录选择，已保留 CLI 默认本地认证。第一轮隔离创建被私有 ROLE 来源检查拒绝，改用私有临时目录向 CLI 交付职责文件，保留原路径限制。第二轮通过，后两轮分别扩展到原会话恢复和 MCP 发起拟稿。发布路径检查、两个 Skill 格式检查及冻结 ADR 差异检查通过。

[结构化证据](summary.json) 记录正式任务与实例、验收范围、私有证据路径和哈希。本目录执行 `sha256sum -c SHA256SUMS` 可复核。
