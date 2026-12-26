# 当前验证入口与历史边界

- 当前产品只从 `main` 构建配套的 CLI、daemon、Worker 和 schema v8。旧库需要[离线迁移](../../docs/operations/deploy.md#从-schema-v7-升级到-v8)。
- Codex 前台为 `openagentx agent open <id> --native` → 官方 `codex resume --remote <Worker socket> <thread>`。本机 owner、权威 AgentSession、socket/PID、thread 和 `terminal.lock` 校验成功后才打开客户端。OAX 不代理其请求、不合成输入回执、不重排前台事件。
- 新负责人可由首个正式 query 建立主 thread；本机 owner 显式执行 `agent create --open` 时，也可经 Worker 与控制面校验初始化空 thread，通过官方 `thread/start`、`thread/name/set` 持久化并验证同 ID 的 `thread/resume`，不启动模型轮次、不创建 Task。已有会话始终复用，初始化响应不确定时拒绝另建。后台 `dispatch`、Mailbox、Task/Run、队列关联和 `recover` 继续使用正式协议。
- 交接新会话前须关闭官方前台；已打开 view 的发布锁会阻止交接。交接期间的新 view 同样被拒绝。旧 Task、uncertain 和冻结 ADR 保持原语义。

## 当前可执行检查

```sh
bash scripts/check-legacy-control-paths.sh --release
go test ./internal/nativeterminal ./internal/cli/fleet ./internal/cli/worker ./internal/runtime/codex
go test -race ./internal/nativeterminal ./internal/runtime/codex ./internal/persistence/sqlite ./internal/api/panel
go vet ./...
go build -o bin/openagentx ./cmd/openagentx
```

| 入口 | 验证内容与边界 |
| --- | --- |
| [mcp_e2e.py](mcp_e2e.py) 加 `--measure-progress` | 测量隔离 HTTPS 下真实 Codex 运行至两个 MCP 客户端可见的时延。使用本地确定性模型响应。 |
| [join_handoff_e2e.py](join_handoff_e2e.py) | 独立 Codex 写者与 `--shared` 共享写者分别验收。验证待交接可见性、本人确认、原线程与正式目录。 |
| [owner_handoff_e2e.py](owner_handoff_e2e.py) | 用独立 PTY、HTTPS、Chromium 和两个 Codex 线程验证管理员恢复与指挥台交接。传 `--binary --web --codex --node --evidence` 各自的绝对路径，设置 `PLAYWRIGHT_MODULE_ROOT` 和 `PLAYWRIGHT_CHROMIUM_EXECUTABLE`。加 `--age` 实等 5 分钟验证复核密码。临时主机适配器启动真实 Worker，不连接正式服务。 |
| [inherit_network_restart_e2e.py](inherit_network_restart_e2e.py) | 私有 UDS 下验证正常释放、失租与环境变化后的新代自动复验。 |
| [network_recheck_e2e.py](network_recheck_e2e.py) | 隔离控制面、Worker 与回环模型验证升级换代、断网零领取及恢复后恰好执行一次。 |
| `OAX_LEASE_SOAK=30m go test -timeout 35m -count=1 -v -run '^TestIsolatedWorkerLeaseSoak$' ./internal/worker` | 八个隔离 Worker 同时续租，区分长轮询等待和请求延迟。 |
| [mcp_e2e.py](mcp_e2e.py) 加 `--router` | 新建私有 HOME、隔离库与回环 HTTPS。官方 Python MCP 客户端、Chromium、真实 daemon 与 Codex Worker 核验授权、跨入口接力、投递恢复、撤权、咨询及自动路由。两个模型上游均为本机确定性夹具。依赖与参数见脚本开头，`--evidence` 必须指向新目录。 |
| [mcp_e2e.py](mcp_e2e.py) 加 `--onboarding` | 同款独立环境，使用隔离服务适配器启动真实 Worker。验证多宿主技能安装、项目发现、原线程交接、未授权确认拒绝、新负责人上线与已连接的两个 MCP 客户端读写。与 `--router` 互斥。 |
| `dynamic_agents_e2e.py` + `dynamic_agents_https_browser.mjs` | 隔离 HOME、真实 daemon/常驻 Codex Worker、HTTPS 与 Chromium，验证 owner 热注册、默认私有脚手架、实时目录、新频道职责摘要与动态问答；检查原 daemon/Worker 不重启、权限拒绝与首次原生窗口。服务管理使用 `dynamic_agents_host_adapter.py` 启动隔离进程，模型上游可用确定性夹具，不能据此宣称已操作宿主 systemd。 |
| `daemon_restart_e2e.py` | 隔离真实 daemon/官方 Codex Worker，连续两轮优雅重启并保留 daemon 缺席窗口，验证 Worker PID/实例/代际不变，以及恢复后正式任务与工具执行。上游模型使用确定性本地夹具。 |
| `deploy_real_process.py` + `deploy_large_compact.py` | 使用 `dynamic_agents_e2e.py --deploy-package DIR --shared-codex` 验证全量停机部署、排空保护、故障回滚及离线压缩；所有服务编排使用显式隔离进程监督器，不操作宿主单元。 |
| `compact_live_worker.py` | 用全新小库与真实在线 Codex Worker 验证停服压缩后的代际、原 thread、任务账本和网络应用状态，以及后续接单；与大库副本的体积、水位和回滚验收互补。 |
| `tests/operations/test_oax_deploy.py` | 默认拦截宿主服务管理命令，在隔离进程夹具中验证只读预检、全停再启动、排空拒绝、自动回滚及离线维护。实际宿主发布须使用经过验收的候选包，按[发布指南](../../docs/operations/deploy.md)执行；测试通过不代表已部署。 |
| `dialogue_https_acceptance.py` + `dialogue_https_browser.mjs` | 独立真实 daemon、流式 HTTPS 代理与 Chromium，验证摘要首屏、频道缓存、按需步骤/历史分页、SSE、权限和退出缓存隔离；通过正式 Worker 协议核对纯续租静默与有意义心跳事件。`--variant baseline/candidate` 比较相同延迟夹具，不代表公网时延；仅使用自建账号与测试数据，不连接正式服务或模型。 |
| `resident_ask_e2e.py` | 隔离正式 CLI/daemon/两个常驻 Codex Worker，验证空 `agent_sessions` 的原 thread 连续性、PTY 可见、工具内嵌套父任务、busy 排队与 queued/running 超时边界。可用 `--model-fixture` 仅替换模型上游（真实 Codex 与工具仍执行，无需凭据），记录 queued、原 Run、恰好一次及 PTY；真实模型模式须显式传入授权环境与认证文件。仅清理自建进程，未改正式单元。 |
| `local_peer_native_acceptance.py` | 独立目录、正式 daemon/Worker、一个只读 query、两次官方 TUI 打开；核对权威会话、实际客户端 argv、内核 socket peer、二进制 SHA 和单 view 锁。只删除所复制的临时认证文件并停止自建进程，不接触正式服务。 |
| `agent_session_handoff_e2e.py` | 隔离完整 handoff；预览零写入、忙时拒绝、直连 view 阻止交接、退出后成功、幂等/CAS、nonce、重启与历史保留。真实模型测试须另行选择执行，不以 Go 测试代替。 |
| `terminal_overview_e2e.py` | 独立 tmux server 的总览和终端入口；通过正式 query 显式初始化，再打开官方 TUI。 |
| `native_model_settings_e2e.py` | 上述 handoff 和终端验收的共享隔离夹具；保留旧文件名以免扩散无关改动。 |
| `tmux_work_spinner_e2e.py` | 正式后台任务与独立 tmux 状态联动；不证明前台输入生成 OAX Task。 |
| `codex_protocol_probe.py` | 官方协议探索，独立于产品验收；其结果不自动证明 OAX 权限或任务链路。 |

确定性模型验收（保留真实 Codex app-server、工具、thread 和 PTY；不会访问模型公网服务）：

```sh
python3 scripts/validation/resident_ask_e2e.py --model-fixture \
  --binary "$PWD/bin/openagentx" --web "$PWD/web/dist" \
  --root /path/to/new-private-ask-fixture --success-wait 60
```

对话载入验收（先构建独立候选及前端，证据目录必须尚不存在）：

```sh
python3 scripts/validation/dialogue_https_acceptance.py \
  --binary /path/to/candidate/openagentx --web /path/to/candidate/web \
  --variant candidate --evidence /path/to/new-private-dialogue-evidence
```

账本清理另按[离线维护说明](../../docs/operations/journal-maintenance.md)在新副本中验证，保留全局序号与非心跳内容对比；不对运行库执行维护。三层优化的本批边界见[接口契约](../../docs/plans/2026-12-06-dialogue-loading.md)。

真实模型运行示例（所有目录必须为新建的独立路径）：

```sh
python3 scripts/validation/local_peer_native_acceptance.py \
  --binary "$PWD/bin/openagentx" --web "$PWD/web" \
  --profile /path/to/new-private-profile --evidence /path/to/new-evidence \
  --codex-auth /path/to/existing/private/auth.json
```

证据应记录源码、构建 SHA、Codex 版本、输入和实际归属；认证内容不输出、不入库。真实验收结果以当批报告为准，脚本更新不代表对应长流程已重验。

## 新批次校验清单

- 历史 `DELIVERY.md` 的原始结论、`evidence/` 与 `SHA256SUMS` 原字节保留，发现旧清单引用了持续演进的源码时，在新批次说明差异，不修写历史。
- 新 `SHA256SUMS` 仅收录当批已定稿的静态报告/摘要，以及 `~/.local/state/openagentx/validation/<batch>/` 内冻结的证据快照。报告内文件使用相对该报告目录的路径；本机证据可使用绝对路径。不纳入校验单自身。
- 禁止把会继续修改的仓库源码路径写入清单；源码版本通过 commit/tree 记录，确需字节证据时先复制成当批不可变快照。长日志、截图与构建工件不入 Git。
- 定稿后在该报告目录运行 `sha256sum -c SHA256SUMS`，退出码必须为 0。已冻结证据不再覆盖；复验使用新目录或新文件名，并保留首次失败。

## 历史脚本

以下脚本保留源码供历史定位，不属于当前发布或执行入口：`managed_collaboration_e2e.py`、`managed_collaboration_recovery_e2e.py`、`native_pending_input_e2e.py`、`resume_timeout_e2e.py`、`resume_timeout_release_smoke.py`、`verify_resume_timeout_long.py`、`deploy_native_model_settings.py`、`deploy_resume_timeout.py`、`rollout_resume_timeout_batch.py`、`agent-removal-live.py`。它们依赖旧前台输入转 Task、旧 schema 或当批固定生产部署清单。

历史复现应检出对应交付报告的源码 commit 并使用隔离环境；例如 `7afdd22` 保留移除前的脚本。`docs/reports/validation/` 内原始证据、SHA256SUMS 和冻结 ADR 不回写，也不作为当前 main 的发布门禁。
