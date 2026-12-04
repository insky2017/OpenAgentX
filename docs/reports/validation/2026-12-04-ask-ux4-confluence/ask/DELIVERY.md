# 常驻 ask 收口（隔离源码交付）

- 结果：本轮新增完整链路通过；仅源码、测试与候选，未安装或操作正式服务、前台。原 `10bbbea8…` 的模型限流失败保留在[旧工件记录](../../2026-12-04-resident-ask/DELIVERY.md)，不把旧证据算成本候选通过。
- 来源：基线 `5b42ab9e60a21f5649165ad4c7ba417829c25b17` 的在途 resident ask 改动，加本提交的四项竞态修正和确定性模型验收入口。术语表与主工作区原内容保留，快照/补丁/index/未跟踪文件备份在本机证据根目录。
- 候选 `/home/sky/.local/state/openagentx/validation/2026-12-04-ask-ux4-confluence/ask-candidate-r2`，SHA-256 `d280617e50a37747f29eeb5ee89f60f8f44f6e9670a4a3b3f5053cc34b605a00`。`go build -trimpath -buildvcs=false`；204 项实际编译输入见 `ask-build-manifest.json`，与交付源码逐项一致。后续 UX 合流必须另建工件并重新验证。

## 完成的契约

正式 local-peer 控制 API 提交持久 query，经原 Worker 和主 thread 同步取最终答案；不再临时 `codex exec` 或旁路 fallback。离线/暂停/排空拒绝入队；忙时正常排 Mailbox 并向 stderr 提示；父链在事务内拒绝自环及多层环路。v7 `agent_sessions` 空表仍按既有绑定复用实际主 thread。只读为提示词软约束，不能宣称 OS 写入沙箱。[完整方案](../../../../plans/2026-12-04-resident-ask.md)。

本轮独立审查补齐四个实证问题：

1. claim 与 queued-only 撤单交错：凭据/租约/代次/fencing/归属先核验，再用撤单审计精确识别该 Worker 已领取的取消条目。只对这一条返回 `QUEUED_CLAIM_CANCELED` 并继续常驻；不吞普通 409。
2. SQLite 写锁等待后重新取准入时间，过期目标/来源租约不被旧时刻放行。
3. Begin 事务核对入队时固定的 backend、thread 和 resume 模式，拒绝规划器 fallback 到新会话。
4. inquiry 派单与 queued-only 撤单保留幂等键，同时禁 HTTP 自动重发和重定向。旧行为在丢首个响应与 307 两类实验中均发送两次；修正后一次且返回错误。

## 实际验收

`resident_ask_e2e.py --model-fixture` 在全新 `ask03` 运行，退出 0，118.245 秒。真实 CLI、隔离 daemon、两个常驻 Worker、官方 `codex-cli 0.174.0` app-server、实际 shell 工具与已打开的官方 TUI；**仅模型 Responses 上游为 loopback 确定性服务**，没有加载模型凭据或重放任何旧任务。模型选择 `gpt-6-astra`、协议实际请求 effort `xhigh`；该证据验证执行和传递，不验证公网模型质量/限流恢复。

- 正常问答实际读取 `fact.txt`，从原 thread 历史取连续性标记；嵌套 shell 内调用普通 ask，父子任务关联正确。`agent_sessions` 为 0 行，两主 thread 和事实文件不变，最后两 Worker 仍 online。
- 忙时 stderr 包含“目标正忙，排队等待中”；API 观察到 queued→running→succeeded。Task `task-9005e840-c2ba-4dc9-918b-8787b383a6f6` 只有 Run `run-d1f9eba3-90b4-499f-8cb5-ba055e5c997a`，stdout 为 `QUEUE_FINISHED`，零取消事件。
- queued 超时询问取消且零 Run。running 超时时 stdout 空，stderr 含原 task_id；Task 为 running，Runtime 已在原 thread `01a24167-644b-78e0-b201-b81ca53b1d42`、turn `01a24167-cb4d-7933-a43a-f3e6962ab2a6` 执行。Task `task-19d14a12-4dcc-415f-b1b9-b999bfed9ed8` 的原 Run `run-102acdb0-2777-425b-8d8b-ac90f2886348` 随后 succeeded，结果 `RUNNING_FINISHED` 可读回，无取消事件或第二个 Run。超时快照中的账本 Run 状态仍为 starting，实际 Runtime running 状态另存，不混同。
- 已打开原生 TUI 依次实显普通、排队及超时后答复；PTY 原文保存在本机。未知目标与自问失败、stdout 空、不增加任务。
- 五包 21 个顶层定向 `-race` 测试退出 0。包含完整 claim→取消→同 Worker 后续接单、事务取时、固定主会话、HTTP 单次写；旧行为的四项隔离负控均按预期退出 1。祖先 1/2/3 层真实 UDS 409 与零写入、空会话表、撤单 CAS 等原定向测试保持。

首次夹具运行 `ask01` 未识别当前 Codex 的 `additional_tools` 命名空间，失败记录保留；补足真实 `functions.exec` 协议后 `ask02` 通过，产品竞态修正后重新构建并用 `ask03` 全流程通过。Go 交错夹具首次漏填 `requested_by`，补齐后通过；负控 overlay 首次参数不齐及修正记录均保留。没有用超时或历史工件替代 PASS。

## 证据与后续

- 本机根目录：`/home/sky/.local/state/openagentx/validation/2026-12-04-ask-ux4-confluence`。`ask03/evidence/result.json`、`busy-queue.json`（逐状态快照）、`busy-queue-proof.json`、`runtime-at-timeout.json`、`running-timeout-proof.json`、各 Task/Runtime 快照及 `native.pty.txt` 可复查。
- 独立安全交互记录：`~/.local/state/openagentx/validation/2026-12-04-resident-ask-cross-check/targeted-race.log` 与 `isolated-negative-control.log`。报告只纳摘要、哈希和路径。
- 本提交先独立收口 ask；接着在隔离分支与 `ux4/integration` 合流，必须全仓回归后才推进 main 与 GitHub。部署及旧旁路单元退役仍由用户另行授权 Guardian；本轮不执行。
