# 发布与动态领域负责人：本批共享契约

基线 42765c3178763df08565e6bcb00104836479a392，schema v7。本批只写本仓隔离 worktree/私有验收目录并最终 push main；正式环境只读，禁止安装、重启、tmux 写入、业务派单、库写入和改历史证据。保护快照见本批 before.json。

## 热注册与发现

- POST /api/control/v1/agents/register，仅本机 UDS；同 UID local_peer 活跃初创 human owner 或合法 owner CLI 管理凭据 + console.control。TCP/Web 即使 owner 也不能注册；agent Principal、operator/caller/viewer 均403，错误显式凭据不得降级local_peer。事务内复核原actor仍是active human owner。
- 请求 {definition:{version:1,agent_id,principal_id,organization_id,display_name,profile:{instructions_path,workspace_root,summary?,capabilities,default_execution_profile_id?}}}；复用正式ApplyAgent事务能力，不直接改库。相同定义幂等200，冲突409绝不覆盖现有工作区/身份。响应 {agent_id,created,replayed}（可加安全metadata）。profile.summary优先显式，单行最多240 Unicode字符。
- 不新增schema版本/破坏性列。摘要持久化复用受控agent创建/更新事件元数据，不能伪装capability；可基于既有文件配置，需保证重启后读一致。ROLE首段fallback仅有界、合法普通文件、拒绝私密路径及明显secret/env文本，异常返回空，不使API失败。
- overview.agents及GET /api/observe/v1/agents中每项保留现字段，附加 summary:string,workspace_root:string,capabilities:string[]；agent_id/display_name/readiness既有契约不变。agent list --json输出 {agents:[上述安全目录项]}，不要求owner以外的读调用升级权限。
- normal SSE支持 aggregate_type=agent,event_type=agent.created/agent.updated，附 agent:{agent_id,display_name,summary,workspace_root,capabilities,status,version}，不含凭据/原始ROLE。先提交事务后发布，幂等重放不重复事件。Console/前端应可刷新注册目录。
- create只写私有workers/identities文件和fleet，不污染业务仓库。文件系统与热注册不能假装跨介质原子：先保护已有文件，持锁、原子rename/幂等；API响应不确定保留可核验恢复标记，禁止盲删已被后台采用文件。--start只启动目标，--open复用正式安全native入口，不隐藏启动模型任务。首次create --open的空thread初始化已纳入本批：实例绑定UDS请求在Worker准入锁内核owner、lease/generation与无活动任务；官方thread/start只建空会话，再用thread/name/set持久化并验证同ID的thread/resume成功，才由正式 POST /api/control/v1/agents/{agentID}/initialize-session 事务CAS发布agent_sessions并审计，不创建Task/Run或调用模型。既有权威thread幂等复用；响应不确定与未发布候选同时阻断初始化重试及普通StartTurn，重启后仍保留保护。

## oax-rollout

- Python3标准库单文件。互斥check/web-only/daemon-only/apply/rollback，compact-journal可单独或配from组成维护升级；from包根固定 openagentx、oax-rollout、web/、verify_agent_readiness.py、manifest.json。manifest format_version=1,schema_version=7,source_commit,files:{相对文件:完整sha256}；拒绝路径越界、symlink、非当前UID不安全写权限和不完整包。不存在的oaxops不覆盖现网Guardian。
- 支持 --from DIR --check/--apply/--web-only/--daemon-only/--rollback [TS] --compact-journal --drain-timeout 60s --force --background --json。隔离路径通过OPENAGENTX_HOME/XDG/local-bin或显式参数，不用本机硬编码。实际参数细节W1统一文档。
- --check严格纯读：不mkdir、不获取创建型锁、不写receipt、不建立control-plane会话、不启模型；结构/文件/服务预检和safe_to_apply分开报告。在当前操作者仍活跃时列出阻塞而非误报可立即停服，check本身可成功完成观察。
- receipt format_version=1,id,mode,status(checking/draining/backing_up/installing/restarting/verifying/rolling_back/succeeded/failed),started_at,updated_at,source_commit,original_online_agents,backup_dir,steps:[{phase,started_at,ended_at,status,diagnostic}],checks,rollback:{attempted,succeeded},error；无密码、token、完整fencing、原始任务正文。仅写操作创建0700目录、0600原子收据。
- safe drain通过正式API分页查全部在途任务及准确runtime thread/read includeTurns=false。writer锁本身可能由idle app-server长期持有，不能当作active turn；需结合官方状态/身份，无法确认则fail closed。不要thread/resume或turn/start做探测。检查到busy等待，超时在任何安装/停服前安全退出。现有协议无全组织准入冻结：使用两次排空核查、破坏动作前复查及异常停止/回滚，收据明确 admission_fence=false；不得把会停止Worker的pause/drain用于daemon-only。无法确认官方runtime状态时拒绝切换。
- cgroup托管实际操作必须systemd-run独立单元。继承在途当前Task时前台不可边等自身排空边永远保持任务：结构化receipt和后台返回方式必须说明，非--force不绕排空。check绝不脱离。
- 备份原二进制/Web/原在线与离线状态、数据库(维护时必须一致性backup+integrity)；web原子交换必须不留下不可恢复空目录。daemon-only严格不重启Worker，重连失败回滚；apply只滚动原在线Worker，离线不启动。回滚恢复同一快照、强验证就绪，回滚失败仍非0记录阶段，不掩盖原失败。schema7不捆绑迁移。显式历史rollback仅恢复工件与服务名单，不回退数据库。compact失败只允许在本次尚未重新开放业务写入前恢复停服后的最终一致性备份；恢复写入后不得覆盖数据库，保留失败现场，避免丢新账本或重放Task。
- daemon 停机唤醒尚未提交的 Mailbox/WorkerCommand 长轮询，返回正式空结果；已开始存储操作的结果完整返回，Worker 对未知写 EOF 的拒绝策略保持。旧运行进程不因替换磁盘工件而获得新行为，首次升级验全量 apply，新版就绪后验 daemon-only 同 PID。异常退出的 Worker 不伪造 released 或继承网络证据，恢复时只能经本机 owner 正式 test/publish 和原绑定版本 CAS 重新验证既有选择。
- 同批真实进程夹具优先于宿主systemd临时单元。单测默认隔离systemctl/systemd-run。W1需要readiness脚本随包可用，而不是依赖部署机仓库cwd。

## 文件分工与验收

W1: scripts/operations/oax-rollout, tests/operations/test_oax_rollout.py, deploy/systemd/user, docs/operations/rollout.md及自身新报告。
W2: domain/SQLite/controlplane/API/client/cli(fleet+admin定义)/cmd；注册、创建、list和后端E2E。需要跨目录额外修改先协调。
W3: web, orchestrator ROLE, README, docs/ARCHITECTURE；仅消费上述协议，不改后端权限。
根代理:契约、合流、验收脚本导航/总报告/候选打包/只读正式check、必要交叉修复。V在合流后独立全量与真实E2E。
所有新大工件/日志/截图在 ~/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/。不得改前批证据；1.25GB副本可由上一批只读备份另复制。双umask全Go/vet/release/Web/oaxops/oax-rollout/oaxctl；真实rollout各模式/坏候选回滚/活跃拒绝/compact；真实HTTPS Chromium动态频道、agent list、常驻orchestrator发现并ask/dispatch；权限组合403；保持daemon与既有worker进程。不以mock代替真实端到端，仅可替不稳定模型上游。
