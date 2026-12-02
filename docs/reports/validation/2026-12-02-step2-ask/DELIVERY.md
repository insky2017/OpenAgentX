# Step 2 沙箱探测与本机 status 修正

后续已完成沙箱修复和同步询问上线。本文保留首次失败及当时的安装记录。[正式 v6 CLI、独立验收与部署](RELEASE.md)

## 首次探测

Codex 0.172.0 在隔离夹具中完成了一次真实模型调用。ROLE 标识正确，进程退出 0，最后答复有 553 字节。模型没有读到仓库里预先放置的值。无模型探针随后确认，`bwrap` 在启动 `cat` 前就因 `Failed RTM_NEWADDR: Operation not permitted` 退出。同一秒，内核记录 AppArmor 的 `unprivileged_userns` profile 拒绝 `bwrap` 的 `net_admin`。最初使用旧版参数的无模型探针另以 2 退出，改用本机要求的 named profile 后复现了启动故障。[真实调用](evidence/exec-contract.json) · [只读探针](evidence/bubblewrap.json) · [用户服务探针](evidence/service-sandbox-read.json) · [内核记录](evidence/apparmor.json)

| 用户验收项 | 实际结果 |
| --- | --- |
| 返回真实跨域代码事实 | 最小读取探针失败，跨域问答待验。 |
| 真实写入被拒且工作区零改动 | 测试 marker 哈希一致。写入子命令未启动，未取得 `EROFS` 或 `EACCES`。 |
| 目标离线或正在执行任务仍可回答 | 已确认离线目标 Quote 的模型配置可读取。离线、忙碌及并发问答待验。 |
| 权限、未知 Agent、空 final 等错误 | 已捕获模型退出 0 但读取失败的实例。产品级负向用例待验。 |

本批交付了命令、身份、沙箱、审计、部署方案和薄 Skill 正文草案。`openagentx ask` 尚未实施、安装。恢复实施需要一个获准的受限执行入口，先以无模型探针在同一沙箱内读回确值、观察到实际写拒，再执行上述真实验收。[Step 2 方案](../../../plans/2026-12-02-step2-ask.md)

## 已上线的 status 修正

产品提交 `6dc4d4a`。默认环境下，离线提示简化为 `openagentx agent resume 'quote-service' --no-open`。参数或环境变量选择的 socket 和凭据继续出现在恢复指令中，确保复制命令后仍指向指定的实例和身份。[独立验收四例](evidence/status-independent.json)

- 正式 CLI 原子更新为 `231ea0fd608408917cccd8d7b64ad042706b5788549282c12254f9755b794428`。构建时逐项校验 Step 1 的 338 个 v6 输入，取 `6dc4d4a` 的 `internal/cli/fleet/status.go` 与 `status_test.go` 替换同名文件，以记录的 Go 版本、环境和命令构建。[来源与工件](evidence/status-release.json)
- 已安装的 CLI 在无凭据文件时以同 UID owner 运行 `status`，退出 0。5 个 Worker 在线，2 个离线，两个恢复建议均为短命令。切换前后实测 schema 6、158 Task 和 158 RunAttempt。daemon 和 5 个在线 Worker 的 PID、启动实例和旧运行工件 `ba9f0b6f…` 一致，六域的 thread、13 个受管 pane 也逐一比对一致。[安装前后读回](evidence/status-release.json)
- main 与 v6 均通过 `go test -count=1 ./internal/cli/fleet ./cmd/openagentx`。main 对相同包的 `go vet` 通过，冻结 ADR 无差异。独立核验还覆盖了显式默认 socket、环境选择的 socket，以及显式缺失凭据时返回 1。[测试记录](evidence/status-checks.json) · [独立核验](evidence/status-independent.json)
