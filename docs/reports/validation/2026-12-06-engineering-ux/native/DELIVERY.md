# Batch U3：交互式 Agent 原生入口与缺窗创建

- `agent open <id>` 在真实交互终端、本机 owner 具备 `console.control`、本机 Worker 配置为 `codex-app-server` 三个条件同时成立时默认原生窗口。非交互、非 owner、非 Codex 保留工作台路径。`--web` 与 `--native`、`--console`、`--no-open` 互斥；原 `--native` 互斥约束保持，旧 `--console --no-open` 组合继续只显示状态。
- `open` 与 `resume --native` 在目标 `OAX:<id>.0` 原地执行现有 `PrepareNativeStart` / `OpenNative`，包括新窗的根 CLI，避免递归创建。其他窗口、总览、分屏或 tmux 外调用先寻找并证明已有原生窗口，唯一且 profile、pane PID、前台 Codex 与受管 thread 对应时才跳转或附着。
- 缺窗时先检查权限、配置、Worker 在线、publication lock、权威会话、受管 socket 与真实 `thread/read`，再仅创建目标 Agent 的受管窗口。新窗调用当前候选程序且显式传递 profile 路径；未就绪不报成功。已有非原生、死窗、歧义身份及竞争修改均保留原保护语义，不覆盖活 pane。创建期间使用 Worker 配置文件的非阻塞 advisory lock 串行化同 profile 的创建者，不删除锁，不改变 writer/lease。
- 候选验收属于隔离 R 证据；没有部署、推送、修改正式 `bin`、Web、skills、systemd、oaxops 或正式 tmux。模型上游仅使用 loopback 确定性 Responses fixture；CLI、daemon、Worker、官方 Codex app-server/终端、tmux 与 PTY 均为真实进程。

## 验收记录

- 影响包：`go test ./internal/cli/fleet ./internal/cli/overview ./internal/nativeterminal` 通过。保留原生根进程恢复登录 shell、准确 pane 绑定、身份冲突、并发改名/选项/respawn 保护测试；补充默认模式权限与配置条件、新增 Web 模式互斥及旧 `--console --no-open` 兼容回归。
- 首轮影响包测试中的 `internal/fleet/atomicfile_test.go` 两项 0644 负向夹具受到调用方 umask 0077 影响，由本批夹具线独立处理；本线未改该文件。旧 scratch 原地收编断言按新入口范围调整，底层 `PrepareNativeStart` 回滚及并发保护断言仍保留。
- E2E 首轮夹具遗漏请求 `meta.idempotency_key`，控制面正确返回 400；修复夹具后第二轮通过默认交互建窗、总览创建、已有跳转、Web 兼容及错误 profile 不改窗。扩展轮 C 的 tmux `set-option -t =OAX` 夹具参数不被 tmux 3.4 接受，已改为精确唯一会话名 `OAX`；原始失败记录保留。
- 最终轮 E 的 8 项真实边界检查通过：非交互仅链接、同 profile 创建锁拒绝且无残窗、TTY 缺 session 只建一窗、tmux 外附着已有窗、总览缺窗创建保留分屏 PID、已有原生跳转不换进程、显式 Web TTY 兼容、缺配置预检失败无残窗。B/D 的 Web 分支使用过启动器记录器，最终 E 已移除并调用真实 `xdg-open`，显式 URL 仅指向本轮隔离 Web 端口；未声称浏览器视觉通过。
- 最终轮、候选 SHA 与证据索引见同目录 `summary.json`、`SHA256SUMS`。长日志、PTY、Task/RunAttempt 原始结果保留在 `/home/sky/.local/state/openagentx/validation/2026-12-06-engineering-ux/native/`。

## 边界与后续

- 本线验证原生入口与窗口归属，不提交真实业务任务；初始化任务仅用于创建隔离受管 thread。
- 没有声称完成安装态、正式 systemd、真实外部模型或移动端验收。全仓合流测试及正式交付由主会话执行。
