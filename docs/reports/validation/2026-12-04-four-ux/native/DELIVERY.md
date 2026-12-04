# 原生终端打开、恢复与跳转

- 2026-12-04 在 `ux4/native` 从 `5b42ab9e` 验收。Go 1.22.4、tmux 3.4、Linux amd64。最终候选 SHA-256 为 `afceb29b937d337aedc9d47f47444475e73ec692a3072591ec7054fcd93684c6`。结构化记录含候选源码树、冻结 ADR 树和原始证据哈希。[验收摘要](summary.json)
- 新开原生终端先通过控制面身份、受管会话、publication lock、Unix 对端和 `thread/read` 校验。OAX 仅在启动进程前绑定调用者的 pane 0。tmux 在一个命令队列内复核并修改窗口，核对 server、session、window、pane、根 PID、名称、Agent 标记及终端选项。子进程已启动后，非零退出保留绑定。无写入回执时按归属不确定报告，调用者可检查实际窗口状态。
- `agent resume ID --native` 复用恢复流程。tmux 内的 `agent open ID --native` 可切到唯一、同 profile、同 thread/endpoint 的已有原生前台。调用者须属于实际 pane 前台进程组。跳转选定现有客户端及 pane ID。同一 pane 存在多个客户端时提示无法唯一定位。
- 普通交互 shell 在内外两种 PTY 上均恢复进入 CLI 时的 termios。受管根进程另按根 PID 和标记决定是否接回 tmux 默认登录 shell。现有窗口名包含 tmux VIS 转义且无法用 `rename-window` 无损回写时，预检提示先手动改名并保留窗口。该行为通过本机 tmux 实测；上游实现会对重命名结果再编码。[tmux 3.4 源码](https://github.com/tmux/tmux/blob/3.4/window.c#L380-L387)

## 验证

原始记录位于 `~/.local/state/openagentx/validation/2026-12-04-four-ux/native/`。以下命令在隔离工作树执行。

```sh
export PATH=/home/sky/tools/go/bin:$PATH
ev="$HOME/.local/state/openagentx/validation/2026-12-04-four-ux/native"
(umask 022; go test -count=1 -v -timeout 5m ./internal/fleet ./internal/cli/fleet ./internal/cli/overview ./internal/nativeterminal)
go build -buildvcs=false -o "$ev/openagentx" ./cmd/openagentx
timeout 65s python3 "$ev/pty_e2e.py" "$ev/openagentx"
```

| 验证 | 观察 |
| --- | --- |
| 完整候选 CLI、真实 tmux 与 PTY | 外部 Bash、OAX 内普通 Bash、受管根进程三条路径均实际启动前台夹具。夹具进入 raw mode，读回 ECHO/ICANON 关闭后以 17 退出。普通 shell 获得 CLI 退出码 1，三处完整 `stty -g` 均与原值相同。根 pane 以原 PID 接回 Bash 登录 shell。 |
| 完整候选 CLI、真实 exec 失败 | 可执行文件存在但解释器缺失。原 pane 回到 `caller`，Agent 标记为空，逐项窗口选项与启动前相同。 |
| 完整候选 CLI、会话锁与跳转 | `resume alpha --native` 连接夹具的既有 thread。另一 PTY 的实际锁冲突退出 1。指定另一 Worker 目录退出 1。同 profile 调用在真实已 attach 的 tmux 客户端中从 `%0` 切至 `%1` 并退出 0，两 pane 的根 PID 没有变化，跳转没有新增原生进程。 |
| `TestNativeBindingVerificationDoesNotOverwriteUserEdit` | 在服务器已经完成写入、CLI 尚未确认绑定时，分别执行真实改名、改 Agent 标记、respawn。三种情况均保留改动、拒绝启动。只注入并发动作的时机。 |
| `TestNativeStartFailurePreservesPaneOwnership` | 实际隔离 tmux 验证预检拒绝、不可逆转义名称、启动失败恢复、已有合法绑定、并发改名/改选项/respawn、启动后异常退出。启动边界使用可控回调。 |
| 针对性回归 | `TestResumeNativeFlag`、`TestNativePaneResumesLoginShell`、`TestIsolatedTmuxNativeOpenIdentity`、`TestIsolatedTmuxNavigationIdentityAndSource`、`TestOpenRequiresAuthoritativeSessionBeforeExposingRuntime` 均通过。四个包及完整 PTY 脚本退出码均为 0。 |

完整 CLI 使用私有 Unix HTTP/WebSocket、配置、实时 OS 凭据检查、锁和编译的前台夹具。控制面记录均为 GET，四轮 RPC 仅 `initialize`、`initialized`、`thread/read`。业务派单、模型调用、正式 service/Worker 生命周期和真实模型输出不在本验收范围。

## 首次失败与复验

- 默认 PATH 未含 Go，首次命令退出 127。补入本机工具链后，原测试 seam 尚未执行新的启动回调，两条旧断言失败。修正夹具以覆盖真实绑定时序，回归通过。
- 首次补偿测试发现 tmux 的转义窗口名无法原样重命名回去。补充可逆性预检与恢复后读回。实际普通名称含单引号、空格和分号的恢复及转义名称拒绝均通过。
- 进程默认 umask 077 将既有三条负例所请求的 0644 文件创建为 0600，导致这三条权限断言失败。在权限负例所需的 umask 022 下完整重跑四包通过。实际安全文件检查保持原样。
- Go 默认 VCS 信息在该 linked worktree 误识别外层仓库。最终隔离候选使用 `-buildvcs=false`，用暂存源码树和 SHA-256 标识，并重新通过完整 PTY 验收。冻结 ADR 对基线零差异。正式安装与运行工件不属于本次子线交付。
