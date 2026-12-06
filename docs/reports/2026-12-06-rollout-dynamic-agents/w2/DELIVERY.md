# W2 动态领域负责人交付

- 实现 UDS 热注册、SQLite 原子身份事务、公共摘要/目录/SSE、`agent create/list` 与首次 `create --open` 无模型会话初始化。schema 保持 7，ADR/历史证据未改；未写正式环境、未重启服务、未操作宿主 pane。
- 基线 `42765c3178763df08565e6bcb00104836479a392`；源码与测试 tree `4713bf82a3a02833486a8156c542562654978642`。候选、日志完整哈希见 `summary.json`。
- `POST /api/control/v1/agents/register` 要求同 UID UDS、活跃 human owner、console.control。解析前核主体，事务再次绑定原 web user/principal；相同定义重放不追加事件，冲突 409；principal/agent/profile/events 整体提交或回滚。summary 保存在受控事件，重启稳定，schema/capabilities 语义不变。
- `agent list --json` 遍历正式 keyset 分页，校验游标，输出 `{agents:[...]}`。overview 全目录与 normal SSE 投影摘要、工作区、能力及现有字段；ROLE 回退只读取有限、无 symlink、合法 owned ROLE Markdown，拒私密/系统路径及明显密钥文本。
- `agent create --id ID [--name NAME] --workspace DIR (--role TEXT|--role-file FILE)` 支持 summary/runtime/model/capabilities/mkdir/start/open/json。缺省 name 为 ID；默认 `.openagentx/workers/identities` 与 owned 0775 业务目录实测通过。私有文件 0600、目录 0700；锁、原子文件、冲突不覆盖；API 不确定保留恢复标记。`--start` 仅启动目标并等待当前代 ready；`status` 提供实时目录入口。
- 首次打开经 Worker 实例 UDS 的 initialize 请求，持 admission/publication 锁，复核 owner/租约/代际/空闲，仅官方 thread/start，不派 Task/Run/turn，沿官方权限默认配置。`POST /api/control/v1/agents/{agentID}/initialize-session` 事务 CAS 发布首个 `agent_sessions(version=1,context_task_id=NULL)` 并审计；既有 thread 重放不覆盖，候选发布失败不另建；不确定启动或未发布候选在进程内及重启后阻断 claim/StartTurn。

## 验证与边界

| 检查 | 结果 |
|---|---|
| API/controlplane/domain/SQLite/admin/fleet/client/Codex/Worker/native/cmd 受影响全包测试与 vet | 通过；Go 1.22.4，原始记录在私有 batch/w2。 |
| 真 UDS + SQLite + CLI + SSE 集成 | 热注册无重启；create 重放/冲突、list/分页、normal SSE、summary 重开读取通过。 |
| 认证组合 | TCP owner 403；operator/caller/viewer + 畸形正文 403；有效 agent-kind owner CLI 凭据 + 畸形正文 403；未知 bearer 401 且无 fallback。agent-kind 管理凭据仅在隔离夹具构造。 |
| 事务故障 | 两注入点回滚全部身份状态与事件；summary 冲突拒绝；initial session 代际/owner/重放/冲突/回滚通过，不生成 Task/Run/Mailbox。 |
| Runtime 协议集成 | 真实 WebSocket 确定性夹具证明一次 thread/start、零 turn/queue；发布失败复用；pending/candidate 阻断本进程及重启后 StartTurn。不是官方 Runtime 实测声明。 |
| 文件边界 | 真 HOME/.openagentx 默认创建、owned 0775 workspace、mkdir 父 UID、symlink/system/private 拒绝通过，业务仓不写脚手架。 |

## 首次失败与剩余项

- 初轮目录遍历 O_RDONLY 打开 `/` 被受控环境拒绝，改 O_PATH/openat 后通过，保留无 symlink 语义。
- 正式账号 API 只创建 viewer/caller，operator 测试改用隔离库角色夹具。未改变正式创建权限。
- 默认角色路径初稿拒绝 `.openagentx`，已精确放行生成的 owned `workers/identities/<id>.role.md`。默认目录夹具曾把环境覆盖设空而触发现有 fail-closed；改 unset 后通过。
- 初期在所有 native open 入口增加初始化破坏旧 native 夹具，已收敛到显式 `create --open`，其余正式 native 入口保持现有流程；fleet 全测通过。
- 官方 Codex、真实 HTTPS/浏览器、无模型首开后真实 ask/dispatch 的证据由 V 独立验收提供，本报告不以协议夹具替代。未知 thread/start 必须先核 provider 现场，本批不引入盲重置。

## 下一步

- 根代理合流提交，由 V 完成官方 Runtime/浏览器真实验收；必要修复独立提交。
- 本目录运行 `sha256sum -c SHA256SUMS` 校验静态摘要与不可变日志快照。
