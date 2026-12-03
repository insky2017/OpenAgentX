# 四项高频体验打磨

- 已完成受控上线。daemon 和六个在线 Worker 的实际运行工件均为下列 SHA；五个原生前台已接回原 thread，HTTP 实际返回的 8 个静态资源与候选逐项一致。
- 源码：`5eea854`（CLI）、`ef71cc7`（Web/只读投影）；schema 仍为 v7。最终工件 SHA-256：`03825f7de99f85056467d493d7680f1df582b9f0ddfb6877c70459ccc4ba1c8f`。
- 六个在线域为 orchestrator、identity-service、oneaxe-voice、rhythm、pay-service、openagentx，切换前均“可开始工作”；quote-service 仅离线，不启动。

## 实现

1. 频道直接显示待审批/待补充角标，进入频道即可处理；页面标题同步待办数。待审批按请求计数，等待补充按任务计数，避免同一审批重复计数。
2. Web 列表/详情只读透出 `parent_task_id`；父卡只显示跨专家子任务，可跳转到准确子任务。同专家继续追问不作为委派。
3. 离开底部显示“回到底部”，恢复后继续跟随；安全 Markdown 代码块一键复制并反馈。保留既有草稿、认证、CSRF、幂等、SSE 游标与离线禁写。
4. `openagentx agent logs AGENT [-f] [-n 100]` 校验 ID 后直接 exec journalctl，不拼 shell。顶层帮助分三层，明确三个工具边界，唯一相近拼写给建议。

观察到 overview 只含 100 个任务与审批，直接使用它会漏掉旧待办/子任务。本批仅为该需求补充既有分页任务查询的 `delegated_from_agent_id` 只读筛选，并读取尚未处理的审批。分页在频道进入/重连时补齐，后续用 SSE 投影更新；不改 schema、角色授权或业务调度。

## 验收与边界

- 合并后的相关 Go 包测试、`go vet ./...`、`check-legacy-control-paths.sh --release`、前端 23 项测试与 PWA 断言、生产构建通过；9 份冻结 ADR 哈希不变。本批没有重跑无关的全仓 Console 已知失败。
- 隔离 v7、真实 HTTP/SQLite/SSE/Worker、Chromium 153.0.8010.12 的 390×844 触控视口通过 21 项交互检查；覆盖 100 项以外待办、跨域与同域关系、标题 2→1→0、审批/补充、草稿/重连、剪贴板原文和滚动跟随。
- 补充使用最终 `03825f7d…` 工件、真实 orchestrator/quote-service Worker，验证从根路径默认总指挥频道，父卡点击准确进入行情子任务，页面跳转没有控制写入。Runtime 为确定性夹具；未向正式业务注入测试任务，不声称实体手机/软键盘或公网 HTTPS 验收。
- CLI 独立 14 案例通过，真实 journalctl 输出、PTY Ctrl-C/SIGTERM、原生退出码已验证；安装件再次核对日志薄封装、帮助、错误命令及实际 SHA。
- 原 `%103` Identity、`%164` Rhythm、`%154` Pay 前台已恢复，使用正式 native 入口、原 thread/socket 和 terminal.lock；其余 pane 与运行中服务保持。校验期间出现其他调用方新建的总指挥任务，按基线时间切分后旧 Task/Run/Mailbox 哈希一致，未干预新增任务。

## 部署裁决

隔离测试证明原“仅重启 daemon、六个 Worker PID 不变”的前提不成立：正式旧工件 Worker 在 daemon 停止后因 `connection refused` 退出；租约未到期时短暂仍显示 ready，过期后正式 attach 变为未就绪。保存首次失败，不重试成成功、不在本批扩写 Worker 重连机制。

用户据此明确授权受控重启。CLI 已原子安装，Web 候选已固定哈希；正式 daemon/Worker 在交接前仍为旧工件 `5c086066…`。独立维护须等待本轮正常完成和六域无在途任务，备份数据库、切换静态资源、重启 daemon、经正式 pause/resume 恢复六域，准确恢复五个原生 pane，核对真实运行 SHA、generation、原 thread、兄弟 pane、旧账本及全域 readiness。任何未完成项必须据实列出。

2026-12-03 23:59:40（UTC+8），独立 oaxops 会话完成唯一一次部署，回执为 `verified`。原发送在 thread/resume 遇到 writer 冲突，历史 uncertain 回执保留。本次由结构化队列交付，等指定操作者 turn 正常结束后开始。

| 在线域 | Worker 代次 | 验收 | 原生 pane |
|---|---|---|---|
| orchestrator | 42 → 43 | 可开始工作 | 仅后台 |
| identity-service | 27 → 28 | 可开始工作 | @30/%103 |
| oneaxe-voice | 27 → 28 | 可开始工作 | @52/%172 |
| rhythm | 25 → 26 | 可开始工作 | @28/%164 |
| pay-service | 29 → 30 | 可开始工作 | @27/%154 |
| openagentx | 25 → 26 | 可开始工作 | @8/%83 |

Quote 保持离线 G55。七个原 thread、五个前台对应的 socket、兄弟 pane、ask socket、配置、schema v7 和冻结 ADR 均已核对。切换前后逐个读取 daemon 与六个 Worker 的 `/proc/PID/exe`，均从旧 SHA 切换到候选 SHA。数据库备份通过 quick_check 和外键检查。发送验收通知前，167 个 Task、167 个 Run 和 234 项 Mailbox 的状态摘要与交接基线一致。私有 UDS 健康和 Web 首页返回 200，匿名总览返回 401，未发现失败的 OAX unit。

原始回执为本批私有目录的 `deployment-result.json`，8 个 HTTP 资源的响应哈希见 `deployment-http.json`。部署检查未向业务域注入测试任务；真实浏览器覆盖范围见上节。

## 首次失败及证据

- CLI 权限负向夹具受宿主 `umask 077` 影响，在测试子进程采用 `022` 后通过；日志首次选用的 Quote 无记录，改为有真实日志的 Identity 验证。Web 工具首次 PATH 不含所需程序，使用已安装 Go/Node 绝对路径后通过。
- 前台维护的只读辅助脚本修复一处语法错误、`/proc/PID/cwd` 权限限制、登录 shell 启动辅助进程的瞬态判断。前台只按精确目标恢复，没有重复重启服务。前台锁核验区分 FLOCK 所有者和 OFD 发布读锁。
- Go 1.22.4 在该子模块路径嵌入了外层仓库 VCS 信息。未安装该误导元数据工件；使用相同源码 `go build -trimpath -buildvcs=false`，以 375 文件源码清单绑定 `ef71cc7`。最终工件经过额外独立总指挥流程验证。
- 独立验收的首次样例、工件更新复验与隔离清理详见 [独立摘要](independent-summary.json)。重启失败与修复过程中记录均保留，不覆盖历史结论。

[结构化交付摘要](summary.json) · [SHA256SUMS](SHA256SUMS)。原始记录、源码清单、工件与前台记录在 `~/.local/state/openagentx/validation/2026-12-03-highfreq-experience/run01/`；浏览器截图、DOM、协议回执及重启反例在 `~/.local/state/openagentx/validation/2026-12-03-highfreq/independent/`，其外部清单包含 53 件证据。原始日志/截图不入库。
