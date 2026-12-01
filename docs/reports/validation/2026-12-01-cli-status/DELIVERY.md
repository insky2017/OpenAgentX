# 本机 CLI 状态诊断

本机可运行 `openagentx status` 查看用户服务、所选 Unix socket、CLI 登录和 Worker 状态。只有控制面返回数据才显示 Worker 计数。首批产品提交为 `eceeee3`，当前安装情况见[第二批审核修正](#第二批审核修正)。

## 使用与安装

- `status`、`agent status`、`fleet status` 在缺凭据或令牌失效时提示显式登录，连接失败时提示检查服务或 socket，权限不足时提示核对角色和 scope。显式指定的 profile 会保留在登录命令中。顶层诊断从已原子发布的凭据文件读取快照，使用正式 GET 接口。
- 本机安装基于十月标题修复的 v6 源码，核对原清单全部 322 项后加入本批改动。原子替换的 CLI SHA-256 为 `5e012cf8b626de47925a15e90c81d200fbea98cccfdc564d581f3453d51155cf`。包含新会话功能的 main 工件单独构建。服务与数据库沿用原部署。[构建依据](evidence/build.json) · [前批源码清单](../2026-10-13-pane-agent-label/evidence/source-manifest.json)
- 安装后直接运行正式 CLI，用户服务为 `active`，socket 已连接，本机缺少默认 CLI 凭据，Worker 显示“未知”，提示 `openagentx console login`。安装前后在运行的 daemon 和五个 Worker 的 PID、systemd 实例 ID、启动时间一致。[安装前后读回](evidence/installation.json)

## 验收

| 验证 | 实际结果 |
| --- | --- |
| 隔离 CLI 和真实 daemon | 17 项通过，覆盖缺 socket、缺凭据、正常登录、二次登录撤销旧令牌、服务断开，以及显式路径含空格和单引号。 |
| 权限与只读行为 | 缺角色和缺 scope 用 Unix socket 协议夹具验证三个入口。真实公开登录为各支持角色签发 `console.read`。顶层查询期间凭据以只读方式打开，未创建凭据锁或打开数据库，前后 45 张业务表内容摘要一致。服务端仍会记录令牌最近使用时间。 |
| Go 与发布检查 | main 与安装候选的四个相关 Go 包通过，发布路径检查通过。全仓测试中 Console 工作流用例的 `review detail did not refresh` 断言失败。原始 `5cbb742` 的隔离副本复现同一失败，其余 Console 测试通过。 |

逐项命令、输出和退出码见[独立验收](evidence/acceptance.json)。文件系统调用与数据见[只读核验](evidence/readonly.json)，首次失败及基线对照见[测试日志](evidence/go-tests.log)。[证据摘要清单](evidence/manifest.json)

## 第二批审核修正

产品提交 `00a7180`。顶层 `status` 用中文汇总五种 Worker 状态，逐个列出非在线 Agent ID 和建议。启动中和排空中提示等待后复查，离线且控制面建议恢复时显示该 Agent 的 `resume --no-open`。缺凭据时先显示“CLI 登录”和可执行命令，再显示“Worker 未知”。会话验证成功且剩余有效期不足 72 小时时提醒显式续登。

- **安装**　使用第一批的 324 个源码输入复现旧 CLI，逐字节比对后仅更新本批两个产品文件及其测试。已安装 v6 CLI 的 SHA-256 为 `06037904576d912cdd34aad825d77ccb994e049c99d61489f371a2a0ac81551e`。正式机缺少默认凭据，实际读回先显示登录原因，退出 1。安装前后控制面和五个 Worker 的 PID、启动时间和 systemd 实例 ID 一致。[工件与安装读回](evidence/followup/build-install.json)
- **独立验收**　隔离 daemon 经正式登录和登记两个 Agent，真实终端分别显示两个离线 ID 和各自的恢复指令。缺凭据时，真实 PTY 与合并输出均先见原因。状态查询前后业务表摘要和本地凭据一致。11 个 Unix socket 协议场景覆盖五态、过期、权限及列表故障。两次验收脚本自身的错误在同一环境修正后续验通过。[实际输出与只读核验](evidence/followup/acceptance.json)
- **回归**　main 和 v6 安装候选均通过四个相关 Go 包。固定时钟验证剩余恰好 72 小时无提醒，少一秒有提醒。全仓 `go vet` 和发布路径检查通过。[检查日志](evidence/followup/checks.log) · [证据哈希](evidence/followup/manifest.json)

### 待办与取舍

| 评估项 | 裁决与重新评估条件 |
| --- | --- |
| 顶层 `login`、命令内续登 | 保留 `openagentx console login` 一个显式入口。同一安装实例上重新登录会撤销该用户此前的 CLI 令牌。状态查询只作提醒，写请求若已发出，应先核对结果。 |
| `agent logs`、未知命令建议、顶层帮助分组 | 后置。当前可用 `journalctl --user -u openagentx-worker@<id>.service` 查日志。下一次帮助改版以用户能否找到正确命令和日志为验收。 |
| `doctor`、SHA/tmux/网络检查、历史备份清理 | 轻量诊断入口统一为 `status`。工件、终端和网络的深度排查，以及备份是否仍供回滚，需要具体故障或清理需求再定范围。 |
| 协作入口及参数收敛 | 后置。先保留原宿主收信和 Worker 托管投递的区别。简化参数需验证发信身份、授权范围和断线重试的幂等键。 |
| Web 产物预览、安装指南附录拆分 | 后置。预览先定义任务产物归属和读取权限。整理手册时把历史验证附录移至交付资料，并保留导航。 |

### Console 验收详情刷新

**待跟进。** 原版 `5cbb742` 和第一批候选都曾在 `review detail did not refresh` 处失败。测试已读回验收决定，随后等待终端显示 `Focused Task` 超时。复现命令如下。

```sh
go test -count=1 ./internal/cli/console -run '^TestIsolatedDefaultProfileWorkflowShowsTaskProgressAndKeepsWorkerResident$'
```

后续核对回执后的详情重载和终端绘制。以隔离 PTY 中接受、退回结果后的聚焦详情均更新，且与正式 API 读回一致为关闭条件。[失败与基线日志](evidence/go-tests.log)
