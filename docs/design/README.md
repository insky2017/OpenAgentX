# 架构与流程文档

本目录索引现行架构、操作指南与历史设计；工程外的阅读文件仅为副本。唯一现行总览为 [docs/ARCHITECTURE.md](../ARCHITECTURE.md)。

当前 main 已移除 Native Bridge，前台仅官方直连；后台仍走结构化 Task/Run。当前命令、发布门禁与验证入口见[原生终端验收](../../scripts/validation/README.md)。下方 2026 年 10 月图册与安装叙述属于对应批次快照，不描述当前前台协议或实时部署。

| 文档 | 用途 |
|---|---|
| [术语表](../GLOSSARY.md) | 统一角色、组件与权限的文档和沟通用语 |
| [现行架构总览](../ARCHITECTURE.md) | schema v7、常驻 Worker/Harness、原生直连、询问与认证边界；源码和部署分别说明 |
| [Codex 登记与原生窗口](../operations/codex-agent-entry.md) | 当前接入、主 thread、原生打开与候选版本边界 |
| [总览操作说明](../operations/overview.md) | 本机免登、只读刷新、已有 pane 跳转与 profile 核对 |

## 历史设计与验收

以下图册与记录保留当批事实，不作为当前协议或部署清单。七视图由同目录生成源维护；文件名中的 `CURRENT` / `current` 属于历史命名。

| 文档 | 历史范围 |
|---|---|
| [OpenAgentX 长会话恢复](2026-10-07-large-session-recovery.md) | 32 MiB 响应上限故障、单域恢复、原 thread/pane 与真实只读验收 |
| [总体架构七视图](current-architecture.html) | 2026 年 10 月总览、任务流、AGY、Bridge、事件与依赖 |
| [七视图说明与源码依据](CURRENT_ARCHITECTURE.md) | 同一历史快照的 Markdown、当时状态与证据 |
| [事件协作与终端方案](event-collaboration.html) | 2026 年 10 月 Native Bridge、异步协作及基础 Overview 交付 |
| [Codex 会话接入图](codex-session-join.html) | 2026-10-05 Skill 准备、CLI/Desktop 路线及当时接管边界 |

HTML下载后可在浏览器中打开；下载整个工程可保留源码和证据相对链接。GitHub文件页显示源码，不直接运行HTML。

2026-10-05 CLI `eb043ca` 已原子安装，`OAX:overview.0` 已替换旧 shell，安装核验时连接在线并列出 18 个 Agent，见[本批 DELIVERY](../reports/validation/2026-10-05-terminal-overview-join/DELIVERY.md)。daemon / Worker 与六域业务原生终端保留 `886ba7f` 原工件及进程，未重启；六域本批仅修正窗口元数据，新原生入口固化适用于以后启动的终端。业务会话连续性和用户 client 选中位置保持。总览按授权 GET 刷新，不调用模型；安装后的真实 `skills/list` 已确认 `$oax-join` 与兼容长名两个同源入口可见且启用；Skill 准备不等于自动接管。当前 Pay 入口为 `OAX:pay-service.0`，历史报告中的 `oneaxe-pay` 保留原样。

此前使用步骤见[Rhythm / Pay 终端与恢复](../operations/rhythm-pay-managed-handoff.md)，2026-10-03 能力边界见[历史切换验收](../reports/validation/2026-10-03-rhythm-pay-managed/DELIVERY.md)。该批次 overview 普通 shell 的记录仍是历史事实。历史图页浏览器检查、截图和校验记录见[文档验证](../reports/validation/2026-10-03-architecture-refresh/README.md)。

现行架构维护 `docs/ARCHITECTURE.md`。历史七视图的生成源为 `architecture-map.json` / `render_architecture.py`，可从工程运行 `python3 docs/design/render_architecture.py` 重现；不要将历史实现状态批量改成今天的状态。接入图和事件图直接维护本目录 HTML 的导航与历史标识。工程外副本不作独立改写；同步须在当次授权范围内进行，仅适配链接并保持正文一致。
