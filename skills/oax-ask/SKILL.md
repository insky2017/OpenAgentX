---
name: oax-ask
description: 在当前会话用 OpenAgentX 向已登记的领域 Agent 同步核对源码、接口或数据结构。
---

先选负责该代码的 Agent ID，问题中写清要核对的接口、字段或文件。例如 `openagentx ask quote-service "分时曲线的数据点包含哪些字段？请列出定义文件。"`。多行问题用 `-` 从 stdin 读取，或用 `@文件`。

退出 0 时直接用 stdout 中的最终答复继续当前工作。失败时查看 stderr，保留尚未核实的问题。需要对方执行修改、部署或其他有副作用的操作时，走正式任务派发。
