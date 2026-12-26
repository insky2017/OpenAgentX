# AGY 领域负责人的日常使用

## 选择调用方式

| 创建参数 | Worker 适配器 | 会话和控制 |
| --- | --- | --- |
| `--runtime agy-acp` | `agy-acp` | 经官方 ACP 恢复已绑定的会话，接收进度，支持单次工具审批和原生取消 |
| `--runtime agy` | `agy-batch` | 逐轮启动命令行，使用进程信号取消，无原生审批 |

两种方式都由 Worker 守候任务。运行中补充的内容在下一轮处理。使用 Web 指挥台或 Console 查看进度，`--native` 与创建时的 `--open` 仅适用于 Codex。

## 新增负责人

先在 Worker 所用的本机账号和桌面登录环境中执行 `agy-graft login --status`。确认未登录时由本人执行 `agy-graft login --no-browser`，按终端提示完成认证。若终端已登录而 Worker 报未登录，核对运行用户和 `XDG_RUNTIME_DIR`，不要复制登录凭据。

```sh
openagentx agent create --id research --workspace /absolute/project \
  --role "核对项目资料，标明依据" --runtime agy-acp \
  --model gemini-4-hydrogen-low --start
openagentx agent status research --json
openagentx agent open research --console
```

ACP 未指定模型时选用 `gemini-4-hydrogen-low`。恢复会话时 AGY 可能重置模型，Worker 每轮在提交问题前核对实际模型和推理档位，无法确认就停止。健康检查只验证登录和协议能力，不创建模型对话。

如果 AGY 返回 `failed to construct executor` 并列出缺失的提示组件，即使协议返回 `end_turn`，也没有收到有效答案。没有调用工具时本轮失败，已调用过工具时保留“效果待核对”。先保留原会话，用隔离副本与新会话对照，勿自动重发或直接更换绑定。旧账本里的这类警告不能当作执行完成的凭据。

已有定义可用 `openagentx agent add --identity /absolute/path/to/identity.yaml`。交互式 `agent add` 默认使用批处理，可指定 `--runtime agy-acp`。新增时可用 `--timeout 1h` 调整默认的 30 分钟执行时限。已有服务配置不会因再次添加而自动覆盖。

## 已有负责人从批处理切到 ACP

1. 先按[发布指南](deploy.md)部署支持 ACP 的版本，发布过程中保持原适配器不变。核对负责人、工作区、当前会话和待处理任务。AGY 历史中的会话 ID 和 OpenAgentX 的 Task ID 分属两套记录。如果预期会话与控制中枢绑定不同，先确认归属和交接范围，切换适配器不会导入其他对话。
2. 确认空闲后，执行 `openagentx agent pause <agent-id>`，等该 Worker 停止。私下备份 `~/.openagentx/workers/<agent-id>.yaml`，原件和备份都用 `0600`。仅将对应后端的 `adapter_id` 改成 `agy-acp`，在已有 `options` 内设置 `models: [gemini-4-hydrogen-low]`。保留 `backend_id`、启动程序、工作目录、职责、网络和会话绑定。
3. 执行 `openagentx agent resume <agent-id> --no-open`，再用 `openagentx agent status <agent-id> --json` 核对新代次网络就绪和可接单状态。用一次低风险追问核对上下文。失败时先查原任务与会话回执，必要时按相同步骤暂停该 Worker、还原备份并恢复。不要重发结果不明的任务。

### 接续另一段已有的 AGY 对话

仅在确需更换会话时，由本机同用户的管理员操作。先退出原会话并确认无人写入。AGY 的会话 UUID 可从原会话获取。先预览，核对当前会话、版本、原目录和登记工作区。

```sh
openagentx agent adopt-session "$agent" --conversation "$uuid" --json
openagentx agent adopt-session "$agent" --conversation "$uuid" --apply \
  --expected-thread "$current" --expected-version "$version" \
  --source-workspace "$source" --workspace "$workspace" --json
```

首次接管若没有当前会话，传 `--expected-thread '' --expected-version 0`。确认时 Worker 通过 ACP 加载历史，核对原对话和模型可用性后关闭句柄，不发起新提问。控制中枢再次核对归属、代次、空闲状态和版本。后续任务沿用登记工作区，旧任务和两段对话各自保留，历史不会自动合并。原目录仍可能出现在历史中，工作目录约定不提供文件系统隔离。

超时或失联时先重新预览核对实际绑定。若需恢复，空闲时用上次记录的原会话 UUID 重新预览和确认。不要重投旧任务。

## 派单、继续与停止

- 在指挥台选“问答”或“执行”，直接在底部输入框继续对话。要关联旧任务，展开答复下的“原文与复制”，点“引用此消息”，或在 Console 用 `/continue <内容>`。“已回复”只表示收到正文，实际效果请核对产物或展开“执行步骤与输出”查看诊断详情。角色文件的修改从下一次运行生效。
- ACP 仅在 AGY 请求权限时转交审批。可在指挥台点“批准”或“拒绝”，也可在 Console 用 `/approve`、`/reject` 决定当次请求，不授予永久权限。结果验收在 Console 用 `/accept [备注]` 或 `/result-reject [备注]`。
- 取消当前任务和暂停接单相互独立。取消不会撤销已经发生的文件修改。连接中断、缺少终态或结果不明时先核对原任务，不自动重试。
- 关闭浏览器或退出 Console 后，Worker 继续运行。每轮结束关闭本轮 ACP 会话句柄，短时复用协议进程，空闲 15 秒后开始回收。排查时用 `openagentx agent logs <agent-id> -n 100`。

[2026 年 10 月批处理验收记录](../reports/validation/2026-10-02-agy-workflow/EXECUTION-LOG.md)
