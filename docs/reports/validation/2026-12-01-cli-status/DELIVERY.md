# 本机 CLI 状态诊断

产品提交 `eceeee3`。本机可运行 `openagentx status` 查看用户服务、所选 Unix socket、CLI 登录和 Worker 状态。只有控制面返回数据才显示 Worker 计数。无法完成诊断时返回 1，仍显示已知的本机信息。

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
