# 同步只读领域询问已上线

本机同 UID owner 可直接运行 `openagentx ask <agent-id> "问题"`，在当前轮读取 stdout。目标可以离线，也可以正在处理任务。多行输入支持 stdin 与 `@文件`，`--json` 另给出请求 ID 和目标。新 Codex 会话已实际发现并启用 `$oax-ask`。[使用与权限](../../../plans/2026-12-02-step2-ask.md) · [Skill 发现](evidence/release/skill-discovery.json)

| 验收 | 实测 |
| --- | --- |
| 宿主沙箱 | 安装前 Codex 0.173.0 的读探针在 bwrap 启动阶段失败。加载 Ubuntu 专用策略后，同一探针读回随机值，实际写操作收到 `EROFS`（errno 30），marker 的 SHA-256 前后一致。沙箱子进程有效能力为 0，内核 userns 限制仍为 1。[前](evidence/release/sandbox-before.json) · [后](evidence/release/sandbox-after.json) · [策略来源与安装哈希](evidence/release/host-policy.json) |
| 真实跨域 | 从 Voice 询问离线 Quote 的分时曲线结构，stdout 与用 Python AST 从源码取出的返回键、数据点键及价格回退字段完全相符，exit 0，stderr 为空。[源码与答复对照](evidence/release/offline-query.json) |
| 正式入口并发 | 用已安装的 CLI，同时从文件和 stdin 向同一离线目标提问。两次分别返回正确的两小时 K 线分组字段、步长与数值回退结果。执行时间重叠，两个不同请求各有三条审计状态。第一份答案附带了正确文件名，按原始输出复核字段及引用后通过。[安装后读回](evidence/release/installed-queries.json) |
| 目标正在执行 | 隔离 v6 Worker 的原任务一直运行，询问读到已知值并报告写拒，工作区逐文件哈希相同。正在执行任务的 thread、writer FLOCK、pane 和进程身份逐项一致。原任务随后成功，单 Run、18 条 Journal。[忙碌前后](evidence/release/independent/busy-summary.json) · [原任务终态](evidence/release/independent/busy-task-finished.json) |
| 失败处理 | 跨 UID 连接实际被拒，显式凭据、未知目标和空 stdin 均返回非零且 stdout 为空。真实模型进程的超时、SIGINT 退出后无本次残留。10 项异常输出另用协议子进程夹具验证，其中含空 final、失败或缺失终态。[权限](evidence/release/independent/cross-uid.json) · [本机负向](evidence/release/local-negative.json) · [取消与超时](evidence/release/independent/negative-cli.json) · [协议夹具](evidence/release/independent/protocol-summary.json) |

## 构建与切换

- 产品提交 `6eb63fe`。正式 CLI 的 SHA-256 是 `3c0501a61ade732036cf56846f4c982ba6949eaffc12ee46050a5d5a4e0df22c`。从 338 项 Step 1 v6 基线保留上一批 status 修正，合入 CLI 入口及 7 个新源码和测试文件。345 个输入经干净目录重建得到相同工件。运行 `python3 evidence/release/rebuild-v6.py /tmp/oax-ask-v6-check` 可在相同工具链下用 Git 源码重建到新路径。[构建清单](evidence/release/source.json) · [重建脚本](evidence/release/rebuild-v6.py)
- 原子替换 `~/.local/bin/openagentx` 后，控制面和 5 个 Worker 的 PID、systemd 启动实例及实际工件 `ba9f0b6f…` 一致。schema 6、六域 thread、8 个受管 pane、158 条 Task 和 158 条 RunAttempt 逐项保持。无本机登录凭据时 `status` 返回 0。[前后快照对照](evidence/release/installation.json)
- main 与 v6 的 Runtime、Fleet CLI、主命令三个 Go 包实跑通过。main 全仓 `go vet` 通过，冻结的 ADR 未变。[检查记录](evidence/release/checks.json)

## 证据适用范围

首次移植遗漏 CLI 入口，首次真实模型询问又遇到新版 Codex 将启动警告编码为错误事件，两次都保留了失败结果。修正运行配置后保留原有失败判断。跨 UID、取消及原始写拒事件取自配置修正前的同一权限和进程管理实现。最终工件另有真实忙碌问答、写拒答复及独立工作区哈希对照，原始模型事件按产品约定不持久保存。[首次失败与差异](evidence/release/independent/first-failures-and-scope.json) · [原始工具事件摘录](evidence/release/independent/real-write-probe-event.json) · [独立验收](evidence/release/independent/README.md)

当前支持登记的 Codex 原生后端和 `inherit` / `direct` 网络模式。宿主使用受限 bwrap 策略，工具使用继承 `:read-only` 的 Codex 命名权限，限制可读目录和网络。目标后端或网络策略不受支持时 CLI 返回错误。早期 Codex 0.172.0 探测保留供比对。[首次探测](DELIVERY.md) · [构建与实测文件校验和](evidence/release/SHA256SUMS)
