# Step 1 交付 · 本机免登录与远程会话续期

2026-12-01 21:38（北京时间）完成本机切换。产品提交 `ac150f7`，正式数据库为 **schema v6**。安装的 CLI、daemon 及五个在运行 Worker 的实际 SHA-256 均为 `ba9f0b6fe25490afbfc76f99e704e05c1d85a18b80d21d9040e4102e1e4edce1`。Web 静态文件由正式监听器逐项抽样读回，`oaxctl` 安装 SHA 为 `11ef368e30184a2954db89ffcf5f205c1dec4c21a7f6087087306f89aeb67998`。[实机结果](evidence/production/result.json) · [进程、服务文件与账本读回](evidence/production/readback.json)

## 用户可见结果

| 入口 | 实测结果 |
| --- | --- |
| 本机 CLI | 无默认 `credentials.json`，`openagentx status`、`openagentx agent status`、`openagentx fleet status` 全部退出 0，返回 5 在线、2 离线。显式选择凭据时仍按所选身份授权。[三条实机命令](evidence/production/installed-commands.json) |
| 远程 PWA / `oaxctl` | 登录或成功续期后有效 336 小时。成功的前台操作仅在剩余严格低于 288 小时时发续期 POST。恰好 288 小时及以上保留原 Cookie 和数据库截止时间。健康查询、后台轮询和 SSE 观察不续期，登出后立即 401。[实装版本 HTTPS](evidence/release/binary-https.json) · [真实浏览器](evidence/web/browser-result.json) · [跨进程客户端](evidence/web/oaxctl-result.json) |
| 受管协作 | Pay 与 Rhythm 经正式 owner 接口从 generation 3 换发至 4，凭据有效至撤销，保存权限 0600。双方新凭据读回成功、旧凭据均为 401。Rhythm 的旧 peer 名 `oneaxe-pay` 经原绑定与角色目录核对后改为 `pay-service`。外部绑定继续使用有限期限。[正式操作](evidence/production/operations.jsonl) · [跨 31 天的协作与撤销](evidence/managed-lifetime-run01/result.json) |

手机使用 PWA 时重新加载页面即可取得新客户端。单独安装了 `oaxctl` 的手机或电脑需更新脚本，才能主动发送节流续期请求。[客户端安装命令](../../../operations/oaxctl.md#首次使用)

## 正式切换

后台执行器确认五域无排队或在途工作后，向当时的 Worker instance 和 generation 各发一次 graceful stop。五条命令均已应用一次，临时使用的旧版 owner 登录已撤销。执行器日志未带出 stop 回执编号，已按各自的幂等键从账本读回五个编号、代次、应用时间和尝试次数。备份通过 SQLite 一致性检查，同时保存异构旧二进制、Web 和 15 个配置文件。随后原子安装候选、重启 daemon、依序恢复五个 Worker。新代次均取得有效租约和新的 fencing 凭据，Codex 健康且可接单。[切换前](evidence/production/before.json) · [数据库备份摘要](evidence/production/db-backup.json) · [切换后](evidence/production/after.json)

| Worker | generation | 原窗口 / 主 pane |
| --- | --- | --- |
| identity-service | 22 → 23 | `@30 / %103` |
| oneaxe-voice | 22 → 23 | `@11 / %155` |
| rhythm | 20 → 21 | `@28 / %164` |
| openagentx | 22 → 23 | `@8 / %83` |
| pay-service | 22 → 23 | `@27 / %154` |

五个 Worker 均保留原 thread。五个窗口中的八个 pane 保留原编号和根进程 PID，现场无需要重开的旧 Bridge view。Voice 的前台命令没有显式 thread 参数，其会话连续性依据是 Worker 原 thread 和原 pane。Quote 与旧 orchestrator 继续离线。158 条 Task 与 158 条 RunAttempt 在备份和切换后的全行摘要逐表相同，离线目标上的排队任务保留。[前后核验](evidence/production/readback.json)

公网 `agentx.oneaxe.cn` 的生效 tunnel 配置 v19 将该域送至 `localhost:18100`，本机解析为 `127.0.0.1`。该 tunnel 进程 UID 为 0，另外两条 UID 1000 的 cloudflared 进程分别为其他 TCP 客户端和其他 tunnel。后者的实时配置及四个运行中的 nginx 配置均未引用控制面 UDS。容器挂载亦已核对。正式 Web TCP 和经校验证书的公网 HTTPS 匿名查询均返回 401。[生效路由](evidence/production/cloudflared-route.json) · [监听与挂载](evidence/production/listener-and-mounts.json) · [nginx 配置核验](evidence/production/nginx-route-review.json) · [匿名实测](evidence/production/anonymous-entrypoints.json)

## 构建与隔离验收

- 从 325 项原 v6 输入重建得到原 CLI 的完整 SHA `06037904…`。本轮工件有 338 项输入。使用 Go 1.22.4、仓库中的两份 Git 源码和六个文件的差异，可重建出与正式进程逐字节相同的工件。main 的 v7 构建单独记录。正式库没有 `agent_sessions` 表，冻结 ADR 文件与 `981cfc6` 一致。[构建指纹](evidence/release/build.json) · [逐文件来源](evidence/release/v6-source-map.json)
- 最终 v6 工件本机黑盒 **10/10**。UID 1001 访问私有 0600 socket 被内核拒绝。在专用可达 socket 上仍返回 401。真实 TLS 下匿名与自报身份头均为 401，Web TCP 上的 CLI session 路由为 404。取证失败、owner/installation 错配、禁用、显式弱权限，以及复用客户端后显式认证失败，另由真实 HTTP 集成覆盖。[本机黑盒](evidence/local/blackbox-10.json) · [跨 UID / TLS](evidence/local/uid-tls.json) · [身份边界回归](evidence/local/owner-cases.log)
- 隔离的日常 CLI、Worker、Codex app-server 和 Console 完成恢复与退出，generation 1 → 2 → 3。另一次真实原生 PTY 两次打开同一 thread，一个隔离 query Run 完成。这组测试使用隔离的构建与服务管理夹具。正式 systemd 和最终工件的证据见上表。[日常入口](evidence/local/lifecycle.json) · [真实原生终端](evidence/local/native-pty.json) · [重开 PTY 记录](evidence/local/native-1.pty.txt)
- Chromium 验证了 9 项前台、Cookie、后台 SSE 与撤销行为，9 个独立 `oaxctl` 进程覆盖并发与文件持久化。受控时钟验证 288h 边界、336h 到期和撤销竞态。长期受管绑定的跨 31 天结果来自推进隔离时钟，任务准入、SQLite 持久化与续办走正式接口。[浏览器与会话测试](evidence/web/manifest.json) · [协作凭据证据](evidence/managed-lifetime-run01/persisted-state.json)
- 在正式库的隔离副本验证了 Web 会话撤销预览、数量冲突、事务撤销，两条 managed 绑定的正式换发，以及切回旧 daemon 后拒绝新凭据。一次复测误用了已换发的副本，生成的 CAS 冲突按预期阻止重复换发。改用新的一致性副本后 13 项通过。171 条 Web 会话的批量撤销仅发生在副本。[首次副本结果](evidence/release/rehearsal-stale-fixture.json) · [最终回退演练](evidence/release/rehearsal.json)
- 在另一个独立 profile 中停控制面后，旧 Worker 因 UDS 断连在 0.146 秒内退出。恢复归档的 daemon、Worker、CLI、Web 后，原 installation 和测试 thread 保留，generation 1 → 2。另用归档的 `oaxctl` 通过真实 HTTPS 登录旧 daemon，跨进程读取 Agent 和 Task 均为 200。此次回退演练未派发业务，旧 Worker 的网络发布及新任务执行不计入结果。[旧 Worker 断连日志](evidence/release/archived-worker-disconnect.log) · [异构工件恢复](evidence/release/archived-service-rollback.json) · [旧客户端 HTTPS](evidence/release/archived-client-https.json)

main 和 v6 的相关 Go 包、两者的 `go vet ./...`、Web 构建与客户端测试均通过。全仓 Go 测试中，Console 历史详情刷新用例仍报 `review detail did not refresh`，沿用上批独立跟踪。[v6 测试](evidence/release/v6-go.log) · [全仓测试](evidence/release/main-go.log) · [原基线复现](../2026-12-01-cli-status/DELIVERY.md)

在 Linux amd64 上使用 Go 1.22.4、Python 3.11 或更新版本，从仓库执行下列命令可重建本批 v6 工件。输出需指定尚不存在的文件。

```sh
python3 docs/reports/validation/2026-12-01-step1-auth/evidence/release/rebuild-v6.py /tmp/openagentx-step1-v6
```

本机私有原始资料位于 `~/.local/state/openagentx/validation/2026-12-01-step1-auth-release.59sq0m9a/`，生产库、环境文件和凭据备份仅保存在该目录。[脱敏证据校验清单](SHA256SUMS)
