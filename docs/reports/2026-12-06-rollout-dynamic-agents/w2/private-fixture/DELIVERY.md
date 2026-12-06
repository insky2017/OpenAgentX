# 热注册集成夹具权限修复

- 首次失败：独立 V 的 `final-matrix01/umask-0002/go-test.stdout` 记录 `TestHotRegisterRealUDSCLIAndSSE` 使用的 manifest 临时父目录不满足 0700，CLI 按预期拒绝。
- 仅在该隔离夹具调用 CLI create 前显式设置临时根目录 0700 并检查错误；不修改产品权限校验，也不修改已验收产品候选。
- `umask 0002` 与 `umask 0077` 下分别运行 `go test ./internal/api/panel -count=1`，两次退出码均为 0。完整输出保留在本批私有证据目录，清单锁定两个静态日志。
- 基线 `bbe9e33`；冻结 ADR、历史报告和其他代理的 tmux 夹具修改均未涉及。
