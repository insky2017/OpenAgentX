# 确定性发布与日志维护

`oax-rollout` 是 Python 3 标准库单文件运维入口。它完成候选校验、只读排空、备份、安装、服务编排、就绪验证及受控回滚，不启动模型、不调用 Guardian，不发送业务任务。Guardian `oaxops` 用于需要模型判断的疑难处理；正常发布使用本工具。

## 常用命令

```sh
oax-rollout --from /absolute/package --check --json
oax-rollout --from /absolute/package --web-only --json
oax-rollout --from /absolute/package --daemon-only --json
oax-rollout --from /absolute/package --apply --drain-timeout 60s --background --json
oax-rollout --rollback --json
oax-rollout --rollback 20261206T120000Z-012345abcdef --json
oax-rollout --compact-journal --background --json
oax-rollout --from /absolute/package --apply --compact-journal --background --json
```

| 模式 | 安装与服务行为 |
| --- | --- |
| `--check` | 严格只读：校验包、现有工件哈希、数据库检查点 schema、服务、全部分页任务及官方 Runtime；不 mkdir、不创建锁/收据/登录会话、不脱离、不启动模型。观察成功时退出 0，是否可立即操作另看 `checks.safe_to_apply`。 |
| `--web-only` | 仅切换 Web；daemon 和 Worker 的进程及启动时间保持不变。 |
| `--daemon-only` | 更新 CLI、运维工具及随包就绪脚本，只重启 daemon。原 Worker 必须自动恢复在线，PID、instance、generation 不变；Web 不动。 |
| `--apply` | 更新工件、重启 daemon，先验证 daemon 的 UDS 与 HTTP，再按原在线名单逐个恢复或重启 Worker，每个完成后验证已滚动子集。原离线 Worker 不启动。 |
| `--rollback [ID]` | 从最近或指定完整快照恢复本次模式对应的工件及原在线服务名单；在线名单已变化则拒绝，避免擅自拉起或关闭领域。历史回滚不回退数据库。 |
| `--compact-journal` | 先在线一致性备份及 integrity_check，排空后逐个停止原在线 Worker、停止 daemon，再制作停服后的最终一致性快照，执行正式 `openagentx admin compact-journal --confirm --vacuum --json`，检查完整性并恢复原在线服务。可独立执行，也可配合 `--from`/`--apply` 升级。 |

`--check`、`--web-only`、`--daemon-only`、`--apply`、`--rollback` 互斥。`--compact-journal` 只可独立或与 `--check`、`--apply` 组合。`--from` 配合独立 `--compact-journal` 也会在停服维护阶段安装候选。

## 候选包

包根固定包含以下内容；Web 是构建后的 `web/dist` 内容，入口在 `web/assets/app.js`。

```text
package/
  openagentx
  oax-rollout
  verify_agent_readiness.py
  web/
    index.html
    assets/app.js
    ...其他构建产物
  manifest.json
```

`manifest.json` 格式：

```json
{
  "format_version": 1,
  "schema_version": 7,
  "source_commit": "完整的40位Git提交SHA",
  "files": {
    "openagentx": "完整的64位SHA256",
    "oax-rollout": "完整的64位SHA256",
    "verify_agent_readiness.py": "完整的64位SHA256",
    "web/index.html": "完整的64位SHA256",
    "web/assets/app.js": "完整的64位SHA256"
  }
}
```

清单必须列出除 `manifest.json` 本身外的全部文件。拒绝路径越界、symlink、非当前 UID 文件、不安全目标文件/目录、不完整包、未知根文件及哈希不一致。祖先按根到目标检查：无保护的组/其他用户可写祖先被拒绝；当前 UID 的 `0700` 上层目录已经阻断其他 UID 访问时，其内部当前 UID 所有的 `0775` 祖先可接受。较深处的 `0700` 目录不能补救其上方已可被替换的目录；目标自身权限和 `RequirePrivate` 仍严格检查。不会寻找或覆盖 `oaxops`。不包含 schema 迁移；当前只允许 schema v7。

安装入口为 `0755`；收据和数据库备份为 `0600`，收据/备份目录为 `0700`。Web 用同文件系统暂存目录与 Linux `renameat2(RENAME_EXCHANGE)` 原子交换：交换前原目录一直可用，失败保留原目录；无需创建一个先移走原目录的空窗。平台不支持原子交换时拒绝切换。

## 路径与身份

默认路径：

| 参数 | 默认值 |
| --- | --- |
| `--home` | `$OPENAGENTX_HOME`，否则 `~/.openagentx` |
| `--bin-dir` | `~/.local/bin` |
| `--socket` | `<home>/run/openagentx.sock` |
| `--http-url` | `http://127.0.0.1:18100`，隔离验收须显式传随机端口 |
| `--database` | `<home>/data/openagentx.db` |
| `--web-dir` | `<home>/web` |
| `--verifier` | `<home>/operations/verify_agent_readiness.py` |
| `--state-dir` | `$XDG_STATE_HOME/openagentx/rollout`，否则 `~/.local/state/openagentx/rollout` |
| `--backup-dir` | `<home>/rollback` |

显式路径优先；不依赖部署机仓库或当前工作目录。正式控制面通过同 UID Unix socket 的 GET 接口观察，不创建 CLI/Web 会话。现有安装须能让本机 owner 读取正式 Console API；拒绝认证错误，不降级读库推断 Task 状态。

Runtime 默认读取私有 `<home>/workers/codex/<agent>/state.json`，以正式 Session API 的 `backend_id=codex` 验证 thread 身份，再连接官方 Unix/loopback WebSocket，执行 `initialize`、`initialized` 和 `thread/read(includeTurns=false)`。不会执行 `thread/resume`、`thread/start`、`turn/start` 或读取任务正文。自定义 `state_dir`、backend ID 或工作目录时，用 `0600` JSON 映射：

```json
{
  "research": {
    "state_file": "/private/runtime/research/state.json",
    "backend_id": "codex",
    "workspace_root": "/work/research"
  }
}
```

新领域尚未创建首个 thread 时，必须同时满足私有 state 为 idle、无初始化不确定标记、正式 Session 为空且 version=0、无 active Run、官方 `thread/loaded/list` 返回空列表，才视为空闲；加载了其他未知 thread 则拒绝。官方方法名及响应以本机 Codex 0.174.0 导出的协议和隔离 app-server 实测核实。该版本的 Unix endpoint 可是私有目录内的 symlink 别名；工具仅对 Runtime transport 验证同 UID 别名及其同 UID、0700 父目录、0600 socket 目标，候选/安装文件仍拒绝 symlink。

以 `--runtime-map /private/rollout-runtime-map.json` 提供。路径须当前 UID 所有且不能由其他用户写入。未知 Runtime、身份不一致、非 idle/active 状态或不可达均拒绝发布。`CODEX_THREAD_ID` 会先与已检查的受管 thread 去重；未归属的调用方 thread 从官方私有 socket 发现唯一加载者。特殊调用方可显式提供 `--operator-thread`、`--operator-endpoint`、`--operator-workspace`。

## 排空、后台执行与并发边界

逐个读取 inventory 中全部领域（包括离线领域）的 `GET /api/console/v1/agents/{agentID}/tasks?limit=100`，所有 cursor 分页均须读完，按 `task_id/status` 校验并拒绝重复项/未知状态；Agent 名单变化则拒绝继续。该入口沿用 viewer + console.read 权限，不扩展 Observe 接口鉴权。queued、dispatching、running、waiting_input、waiting_approval、cancel_requested 均阻塞。官方 Runtime 的 active 也阻塞；idle app-server 长期持有 writer 锁是正常状态，不能仅凭锁把它判作正在执行。

写操作在所选 `<home>/rollout.lock` 上持有互斥锁，改变收据目录不会绕过同一安装的互斥；只读检查不创建或获取该锁。

默认 `--drain-timeout 60s`，也接受 `2m`、`0s`。忙碌超时在任何安装/停服前退出。备份后、每次破坏动作前再次检查；发现新活跃工作停止后续步骤，已切换则先复核排空再尝试回滚。`--force` 只显式越过已确认的活跃工作，不越过未知状态、身份、权限和工件完整性错误；不会重放任务。

当前 API 没有全局维护冻结协议，原生前台也可在最终检查后开始新 turn。因此收据固定记录 `admission_fence=false`，只读双检不能承诺原子全组织静默。特别是 daemon-only 不调用会使 Worker 停机的 `agent pause`/drain。遇到恢复前新工作或未知状态时，回滚会阻塞并保留失败现场，不为完成回滚强杀新任务。

从 OpenAgentX Worker/Guardian 托管 cgroup 执行写操作时，自动使用独立 `systemd-run --user` transient service；也可主动传 `--background`。调用返回 `status=accepted`、操作 ID 和 `receipt_path`，随后应结束当前调用方任务，让独立单元等待其排空。`accepted` 只是接收成功，不是发布成功。未结束的调用方会正常阻塞，超时退出；工具不自动取消自己的上游 Task。`--check` 永不后台化。

受管操作者的 thread 若已在本次通过正式 `thread/read` 核验、归属原在线 Agent，且其服务由本次明确停止，或在本次 daemon 重启后被观察为失活，则仅在服务仍 inactive 且 MainPID=0 的窗口将它识别为“已知受管操作者已停止”。收据分别记录 `explicitly_stopped` 与 `observed_inactive_after_daemon_restart`，不把已停止 Runtime 伪报为空闲；无需重新扫描已消失的操作者端点。新 Worker 启动后撤销该识别，恢复官方 thread/read。未知外部 thread、未验证归属与原离线领域仍拒绝，继承的 operator thread 不会被清空。

后台单元采用 `Type=exec`、`UMask=0077`、独立 control-group，不改写或安装宿主 unit，不借用现有 Worker/Guardian cgroup。所需环境通过变量名传给 systemd-run，不把凭据值放到参数或收据。

## 首次升级与 daemon-only 边界

部分旧 daemon 会在停止时直接关闭尚未提交的 Mailbox Claim 长轮询，旧 Worker 收到 EOF 后按不确定写保护退出。替换磁盘二进制不能改变已经运行的旧进程行为；因此首次升级应使用 `--apply`，需要日志维护时使用 `--apply --compact-journal`。新版 daemon 部署后，才可验证同 PID 平滑的 `--daemon-only`。

apply 在 daemon 的 UDS/HTTP 就绪后，登记本次中断后实际已停的原在线 Worker（`checks.daemon_interrupted_agents`），按原名单逐个恢复或重启；每步仍完整检查全部领域任务和存活 Runtime，出现新任务则停止并进入受控回滚。daemon-only 的成功条件不变，旧版本不满足时保留非零失败和回滚后的身份变化，不冒称无中断。

每个需要重启的原在线 Worker 采用 stop→正式 offline→单次 start：停服后继续按同一旧 instance/generation 读取 Console，等待正式状态变为 offline，并确认服务没有自行重启；仅进程退出不代表租约可交接。等待以 `--readiness-timeout` 为界，保持全任务与存活 Runtime 排空检查，超时不尝试注册、不强制回收租约。`checks.worker_handoffs` 记录等待、offline 确认、单次启动及就绪阶段。新 Worker 若实际退出立即失败，不通过反复注册掩盖结果。

网络重核前要求新 instance、递增 generation、正式在线以及实际官方 Runtime 空闲。Console 的 backend health 在网络尚未 applied 时会投影为 unavailable，因此不把它作为重核的先决条件；正式网络 test 自身核验 Runtime/传输健康，applied 后仍必须通过最终 Console healthy/readiness。

恢复后的 Worker 如果尚未应用网络绑定，工具只对本次重启的原在线 Worker 调用既有正式网络 test→publish。preflight 记录原 published mode/profile 与版本；本机 owner 权限、当前 Worker instance/generation 和绑定版本 CAS 均由正式接口核验。工具保留 inherit/direct 原选择，生成协议规定的新 policy/revision 并等到当前代 applied；原来已 applied 的绑定不写。缺失绑定、命名 profile、外部并发改版均拒绝，不替用户选策略。此流程也覆盖失败回滚恢复的 Worker，正常 daemon-only、check、web-only 不写网络。

网络 POST 使用操作 ID、Agent、backend、generation 派生的稳定幂等键。响应丢失或畸形时收据记录 `*_uncertain`，本次不再提交网络命令，自动恢复若因此受阻则明确失败并保留现场；不能把重试当作成功。`checks.network_revalidations` 保存 test ID、身份、原/新 revision 与结果，不保存网络策略内容或凭据。

## 本地 HTTP 工件验证

`--check` 比较实际已安装 Web；切换后比较候选 Web，daemon-only 比较原 Web，回滚后比较快照 Web。对 `/`（对应 `index.html`）和 `/assets/app.js` 发起真实 GET，并将响应原始字节 SHA256 与对应工件哈希比较，不能只凭磁盘文件存在或 UDS 正常报成功。非 200、重定向、压缩响应或内容不符均失败；切换后的失败进入既有受控回滚流程，回滚也必须通过 HTTP 验证。收据保留每次探测的来源、时间、预期/实际哈希，包含首次不匹配证据。

仅接受无凭据、query、fragment 的 loopback `http://` origin，直接连接已验证的回环地址，不使用代理环境、不跟随重定向；当前不扩展 HTTPS/CA 配置。私有进程夹具监听随机 TCP 端口并显式传入；真实验收也必须选择本次隔离 daemon 的 HTTP 地址。

## 备份、恢复与回执

`<backup-dir>/<id>/snapshot.json` 记录原工件哈希、缺失状态、路径、原在线/离线名单及模式；原二进制、Web、就绪脚本和一致性数据库副本同目录保存。回滚前逐个复核 SHA256，不改变历史证据。原来不存在的维护工具和就绪脚本会恢复其缺失状态。

日志压缩失败，仅在本次尚未重新开放写服务时，自动恢复本次停服后的最终数据库快照，并清除旧 WAL/SHM 后验证数据库和原在线服务。数据库已重新开放写入后，禁止覆盖旧快照，以免丢失新 Task/RunAttempt/Event 或重放业务；收据明确记录数据库恢复被拒绝，保留现场。历史 `--rollback` 只恢复工件，不撤销已经成功的心跳压缩，也不倒退业务数据库。

坏 daemon 等待期间若原在线 Worker 因失租自行退出，失败回滚会恢复这些实际已停的原在线 Worker，不启动原离线项。daemon-only 的成功路径仍要求 PID/instance/generation 不变；失败恢复若重建进程，收据的 `rollback_restarted_agents` 和 `rollback.worker_identity_changed` 如实记录中断，原操作仍失败且非零。恢复前仍复核新任务，不为恢复强杀业务。

每次写操作的 `<state-dir>/<id>/receipt.json` 使用 `0600` 临时文件、fsync 和原子 rename 更新，状态包括 checking、draining、backing_up、installing、restarting、verifying、rolling_back、succeeded、failed。回执包含阶段时间、原在线名单、备份路径、安装及进程状态、检查与回滚结果，不含凭据、完整 fencing、任务正文或原始 Runtime 输出。子命令非零、畸形 JSON、缺语义终态、就绪失败均失败关闭；自动回滚成功也保留原操作失败和非零退出码。

默认服务管理器路径会核验 `/proc/<MainPID>/exe` 的实际二进制 SHA256。daemon-only 的 Worker 对照原工件，apply 对照候选工件。隔离 `--systemctl` 适配器不能冒充这个证明，回执注明实际进程工件验证应由其验收夹具承担。

若受管工具位于受限用户命名空间，读取正式进程的 `/proc/<MainPID>/exe` 可能被内核拒绝。此时检查不会降级为仅看磁盘文件；应在本机 owner 登录终端执行只读 `--check`，或明确使用执行后回收的独立只读检查单元。`--check` 本身不自动创建单元。实际写模式仍按上述 cgroup 规则脱离，并等待调用方结束后排空。

## 隔离验收

```sh
python3 -m unittest discover -s tests/operations -p test_oax_rollout.py -v
```

测试默认将 `systemctl/systemd-run` 替换为拒绝执行的私有脚本；进程夹具通过显式 `--systemctl` 注入，仅启动私有 HTTP/官方形状 WebSocket 进程，不创建宿主 unit。覆盖分页排空、纯读目录不变、Web 交换故障、daemon-only PID 不变、原在线逐个滚动、坏候选回滚、压缩失败恢复、历史回滚不倒退数据库与新任务竞态。此夹具不是完整 OpenAgentX E2E；正式批次另以真实 daemon/Worker、官方 Runtime 及生产库只读副本验收。

真实 daemon/Worker 验收可导出独立的进程监督适配器；该文件不依赖测试目录，不接触宿主 systemd：

```sh
python3 tests/operations/test_oax_rollout.py --materialize-adapter /private/systemctl-adapter /private/supervisor
```

在私有 `supervisor/control.json` 的 `process_commands` 中，以 unit 名映射 `{argv:[...],cwd:"...",env:{...},ready_socket:"可选Unix socket",log_file:"可选脱敏夹具日志"}`；预先建立 `supervisor/control/`。适配器记录真实 PID/start_ticks，show 核实进程仍存在且非 zombie，stop 使用 pidfd 并复核启动时间；不会向复用 PID 发送信号。`--systemctl /private/systemctl-adapter --detached-child` 仅用于此类显式隔离适配器，所有 CLI、库、Worker 配置和 Runtime 必须指向该隔离安装。正式默认 systemctl 路径还会核验 unit 的 `ExecStart` 与本次安装路径相符，拒绝“候选写隔离目录、服务却指向另一个安装”的组合。

既有安装工件（Web、CLI、rollout、verifier）的只读校验、备份和替换目标允许一个窄权限例外：若完整父链已验证安全、存在当前 UID 所有的0700祖先，当前 UID 所有的目录/单链接普通文件可以保留组可写权限。world-writable、symlink、外部 owner、缺私有祖先仍拒绝。候选包、数据库、凭据、备份快照验证及通用 RequirePrivate 不放宽。check/backup 不修改源权限；新备份副本先收紧私有权限（目录/工具0700、Web文件0600），再用严格校验验证。新安装或恢复的CLI、rollout、verifier始终0755，Web目录/文件分别0700/0600。

若坏候选使 daemon restart 失败，收据分别保留命令是否成功与服务前后实际变化，不能将已停止旧 daemon 误报成重启成功。daemon 离线时，回滚门禁同时核对原 Worker MainPID 与启动时间；官方端点在退出过程中暂时消失时，仅在 readiness_timeout 内做只读等待，直到该原服务确认为 inactive/MainPID=0且启动时间不变，或原端点恢复并证明 idle。外部进程替换、active Runtime、持续未知均拒绝恢复；不强杀、不重新投递任务，也不跳过后续正式 offline 租约交接。
