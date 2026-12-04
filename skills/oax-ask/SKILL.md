---
name: oax-ask
description: 在当前会话向在线领域 Agent 的常驻主 thread 提交 query 任务，并同步取得事实答复。
---

先选负责代码的 Agent，例如 `openagentx ask quote-service "分时曲线包含哪些字段？请列定义文件。"`。问题支持文本、`-` stdin、`@文件`；可用 `--from AGENT`、`--timeout 3m`、`--json`。

- 目标必须在线且可接单；忙时排队。使用目标原有工作区、职责和主 thread，任务与回复可在正式控制面及原生前台观察。
- 标准提示词要求只核查和作答，不改文件/服务。这是软约束，不提供独立只读沙箱。写操作走明确授权的 dispatch。
- Worker 通过实时任务上下文自动关联父任务，服务端复核活跃祖先链；不得自问或绕过环路保护。
- exit 0 的 stdout 是完整最终答复；`--json` 含 request_id、task_id、target、answer。诊断和回执在 stderr。
- 等待超时只撤销仍 queued 的本次任务；已开始的任务不被强杀。按 stderr 的 task_id 执行 `openagentx task show AGENT TASK`，禁止重新 ask 冒充续等。
