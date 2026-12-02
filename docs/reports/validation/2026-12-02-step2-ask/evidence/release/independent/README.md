# Step 2 独立验收证据

- 最终真实 CLI：`3c0501a61ade732036cf56846f4c982ba6949eaffc12ee46050a5d5a4e0df22c`。隔离 v6 daemon/Worker 为入口补丁前候选 `e25d4f72…`；实际运行 SHA 见 live-before/after。
- busy 原任务运行时独立 ask 成功，实际 writer FLOCK、thread、pane、进程身份与工作区逐文件 SHA 保持；原任务随后 succeeded、单 Run、18 条 Journal。见 busy-summary 与 busy-task-finished。
- 普通写探针实际 `errno=30 EROFS`：原始工具事件来自警告修正前同沙箱诊断；最终 CLI 答复与独立工作区哈希对照通过。最终 CLI 原始事件流未持久化，不将其宣称为同一份原始流。
- 跨 UID、真实 runtime 超时和 SIGINT 取消均非零且 stdout 为空。异常输出 10 项为协议解析子进程夹具，不冒充真实 CLI/模型 E2E。
- 首次失败及部署候选差异见 first-failures-and-scope。每次 Task dispatch 前后 thread 的变化发生在 ask 之前，本报告只证明 busy 任务的当前 thread 未被 ask 触碰。
- 所有操作只涉及临时身份、私有目录、专用端口/UDS/tmux、无网络容器；隔离进程已清理，正式服务和业务任务未操作。

## 下一步

- 主代理按本轮范围合并证据并核对后续候选影响；不因本报告宣称正式六域部署已完成。
