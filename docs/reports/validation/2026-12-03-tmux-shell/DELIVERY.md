# 受管窗口的标签与交互 shell

验收以两项用户操作为准。

- 选中 Identity、Rhythm 时能看到窗口编号和名称，开始工作时原标签旁增加 spinner，空闲时恢复原标签。普通窗口及自定义主题格式保留。
- 在受管原生 pane 中退出 Codex，能在同一 pane、原工作目录的交互 shell 中执行命令。已经从 shell 打开的 TUI 返回原 shell。检查成功、异常退出、同窗其他 pane 及后台 Worker 的行为。

使用隔离 tmux 做退出和实际 shell 输入测试。正式环境用原 pane、启动时钟、thread、Worker 与 tmux 选项核验连续性。

## 核验结果

- 原因是 spinner 安装逻辑将只剩 spinner 后缀的局部格式当作完整格式。Identity 和 Rhythm 空闲并被选中时因此显示为空。现按对应的 tmux 主题格式补全。正式机仅修复这两个窗口，读回为 `1:identity-service` 和 `5:rhythm`。[选中窗口](selected-window.json)
- Fleet 可直接把 CLI 作为 pane 根进程启动，原先退出后 tmux 保留死亡 pane。现在仅受管 pane 0 的根 CLI 在清理终端锁和终端模式后执行 tmux 默认登录 shell。独立 tmux 3.4 和官方 Codex 0.173.0 实测 `/quit` 后根 PID 和 pane 均保留，实际键入的随机校验值、shell PID 与工作目录一致，独立 Worker 在线，终端锁已释放。[正常退出](exit-shell.json)
- 初次夹具在新的 zsh 首次启动流程中提前输入，未取得命令回执。复验显式提供私有提示符并等待交互就绪。原生启动异常、从已有 shell 再次调用和普通窗隔离由既有真实 tmux 集成测试核验。[首次记录](exit-shell-first.json)
- 正式安装与逐域重开随本次统一版本发布记录。[发布验收](../2026-12-03-unified-runtime/DELIVERY.md)
