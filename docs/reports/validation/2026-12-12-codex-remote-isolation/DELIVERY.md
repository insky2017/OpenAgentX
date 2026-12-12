# 2026-12-12 仅由独立 Codex daemon 提供远程控制

## 部署范围

4090 的六个 Worker 共用 Codex 家目录。Adapter 在环境过滤之后为本地 app-server 添加 `CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED=1`。未改系统级环境、远控偏好、模型、账号或历史会话，未手工删除写锁。该开关仅决定启动状态，后续显式启用及未来 Codex 版本需另行核验。

- main 修复 `b559ca2679a1a30d05341adcce39a659aba336ae`，生产修复 `001009f26f96218cc296ef5906515b21e460befe`。从 `a366f2d` 重建的二进制与原安装件逐字节相同。生产只加入本修复，未带入主线其他变更。
- Go 1.22.4，构建参数 `-trimpath -buildvcs=false`。安装件和六个 Worker 的进程 SHA-256 均为 `04a4ceb314db6a01258a73717a4ed449f3b3ba6f4fcacc042badadebd8d23548`。控制中枢 PID 536015 保持旧进程，独立 Codex 0.177.3 daemon PID 4177892 保持运行。Fleet v1，schema v7。
- 旧件 `9a8994b0e3111595a0f3d3aa993c6aef5a1cc46a2882c6430b5e45f10b8096f3` 备份在下述证据目录的 `openagentx.previous`。若需回退，应先核验哈希，原子替换安装件，逐个确认空闲、重启并复验就绪。回退会重新引入远控竞争。

## 实测结果

| 服务 | 代际 | 远控状态 | 加载会话数 |
|---|---|---|---|
| identity-service | G31 → G33 | errored → disabled | 1 → 1 |
| orchestrator | G46 → G48 | errored → disabled | 1 → 1 |
| pay-service | G33 → G35 | errored → disabled | 1 → 1 |
| openagentx | G29 → G31 | errored → disabled | 6 → 1 |
| oneaxe-voice | G31 → G33 | errored → disabled | 3 → 1 |
| rhythm | G29 → G31 | errored → disabled | 2 → 1 |
| daemon | 保持运行 | connected → connected | 0 → 0 |

六个 Worker 的 Codex 后端健康，主会话和对应内核写锁核对通过。实例、代际、fencing 摘要及网络绑定见 [summary.json](summary.json)。Quote 保持离线。加载数为瞬时快照，空闲会话和子代理可能被卸载，未将多会话判为异常。

Router 和 agy-graft 的旧锁随 Worker 退出释放。通过独立 daemon 的 `thread/resume` 实测两者均能恢复，内核写锁当时均归 PID 4177892。验证连接关闭后两者空闲卸载，复查未被 Worker 占用。未投递模型任务，未验证手机 UI。独立 daemon 的 ChatGPT 连接经 Mihomo Guard，持久偏好仍为 1。

北京时间，切换前 600 秒内 Codex 远控日志有 116 条 409 Conflict，含 114 条 already online。串行切换期间仍有旧进程竞争。全量切换后 19:53:06 至 19:54:16 共 70 秒内，两项均为 0。统计按日志行计，未计入 OpenAgentX 注册阶段的本地错误。

## 首次失败及恢复

1. 新回归测试在原代码上失败。修复后，生产和 main 均通过 `go test -count=1 ./internal/runtime/codex ./internal/runtime/network`。构建临时目录改到 /home，测试使用常规 umask 022，解决私有目录模式干扰的权限断言。
2. 根分区一度无可用空间，systemd PrivateTmp 创建失败。已将三份已结束测试的插件缓存校验迁至 `~/.cache/oax-tmp-1212/`，原路径保留符号链接。临时目录和 Unix 套接字复验通过。根分区余量仍低，需单独处理。
3. 升级前的网络绑定记录仍使用旧 Codex 指纹。首次启动出现本地 STALE_VERSION 和旧租约有效期间的注册重试，首台 50 秒检查超时。等新实例稳定后用 `openagentx agent resume <agent> --no-open --wait 3m` 按现有 inherit 模式复验并发布网络绑定，未直接写库。逐台核对新一代就绪后继续。最终项目就绪脚本和 schema 校验通过。

原始证据保存在 `~/.local/state/openagentx/validation/2026-12-12-codex-remote-isolation/`。本目录执行 `sha256sum -c SHA256SUMS` 可核验报告和摘要。
