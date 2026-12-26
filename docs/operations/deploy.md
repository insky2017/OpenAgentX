# 一键部署与恢复

在 OpenAgentX 仓库中运行 `oax-deploy`。首次安装命令用 `install -m 0755 scripts/operations/oax-deploy ~/.local/bin/oax-deploy`。已有运行中的本机安装依赖 Linux、用户级 systemd、Python 3、OpenAgentX 控制中枢和 Worker 的正式接口。源码构建还需要 Git、Go、Node.js 和 npm。

| 调用 | 行为 |
| --- | --- |
| `oax-deploy` | 从当前工作树构建 CLI 与 Web，停机重装全部受管进程。 |
| `oax-deploy --repo DIR` | 指定仓库。也可以设置 `OPENAGENTX_REPO`。 |
| `oax-deploy --from DIR` | 使用完整的本地包，执行相同的全量切换。 |
| `oax-deploy --check --json` | 只读检查当前安装，附加 `--from DIR` 可校验包。忙碌时查看 `checks.safe_to_apply` 和 `blockers`。不会构建、写收据或操作服务。 |
| `oax-deploy --migrate-v7-to-v8` | 明确执行一次 v7 到 v8 的停机迁移。可加 `--from DIR` 或 `--repo DIR` 选择候选版本。 |
| `oax-deploy --rollback ID` | 按同样的停启顺序恢复备份的工件。省略 ID 使用最近的快照。当前名单与备份不一致时拒绝恢复。 |
| `oax-deploy --compact-journal` | 单独停机整理账本。可加 `--from DIR` 同时安装。常规部署保留历史。 |

## 每次部署的约束

1. 在私有临时目录中复制 Git 管理和未忽略的新构建输入，包含本地修改。Go 使用只读模块依赖，Web 运行 `npm ci` 和 `npm run build`。构建前后比较 HEAD 和输入摘要。源码构建只应在可信工作树执行。
2. 在 `~/.openagentx/deploy.lock` 上互斥。冻结原在线名单，经正式接口检查任务、执行和会话，空闲后才备份工件和 SQLite 并开始关闭。没有全局接单冻结，每次暂停和停中枢前都重新检查。若中途出现新工作，停止后续停机，尝试恢复已确认停下的域。
3. 对原在线 Worker 执行 `openagentx agent pause`。等待旧租约离线、服务停止、进程退出，随后停止中枢。确认用户服务组清空、控制套接字无人监听后替换 CLI、Web、部署和验收工具。相同版本也执行完整重启。
4. 先启动中枢并验证 Unix API 和本机 HTTP。逐域检查原在线名单，每域至多发起一次启动，再逐域核验新实例、代次、原会话和网络绑定。恢复期间已接单的域继续工作，其他域照常启动。原离线领域保持离线。最终核对 CLI、attach、进程工件与 HTTP 实际返回的首页和 app.js。
5. 独立 Codex daemon、手机会话和 tmux 不在启停范围。共享模式核对原对端 PID 和绑定线程。网络选择已在新代次生效时直接验证。遇到 `NETWORK_REVALIDATING` 时等待后台完成自动复验。请求结果不确定时保留该域的收据，禁止自动重发，继续核验其他域。

### 网络核验与恢复

发布前按在线 Worker 当前登记的唯一后端核对网络绑定。缺少当前绑定时，工具会在停服前中止。切换执行底座后保留的历史绑定列在收据的 `checks.inactive_network_bindings`，不参与本次网络发布或新代次验收。

本机 Worker 换代后按已生效的 `inherit` 或 `direct` 策略自动探测。部署工具在就绪期限内等待，核对同一新实例、租约、原绑定版本与策略，再核对健康度和接单状态。等待超时或管理员并发改绑时保留失败收据，继续核验其他域。若后台没有进入自动复验且原绑定需要重发，工具只对空闲目标按原选择测试和发布。命名网络配置沿用显式授权流程。

出现 `RUNTIME_IDENTITY_CHANGED` 时先核对执行程序版本。确认升级可信、该域没有在途任务或活跃前台操作后，只对该负责人执行 `openagentx agent pause <id>`，再用 `openagentx agent resume <id> --no-open` 重新登记。用 `openagentx agent status <id> --json` 核对新代次、原会话及就绪状态。不要反复发布旧代次的网络配置。

### AGY 与忙碌判断

部署核对当前代次的 AGY 登记、原会话、活动 Run 和服务 cgroup。只接受 `agy-batch` 搭配 `argv` 或 `agy-acp` 搭配 `acp-stdio`。同次发布内适配器须保持一致。要改用 ACP，先发布支持新协议的版本，再按 [AGY 使用指南](agy-daily-workflow.md)单独切换目标 Worker。

没有活动 Run 但组内有子进程时，每 100 毫秒复查一次，最多 10 次，覆盖短时健康探针。ACP 进程可在最后一轮后短暂保留，空闲 15 秒后开始退出。若此时仍显示 `unverified`，等子进程退出后再核对。必须确认组内只剩原 Worker 主进程、没有子组且租约身份一致。不得凭进程名放行。

排查登录时，在对应 Worker 的用户和代理环境里用配置的入口执行 `agy-graft login --status`（直接安装的入口用 `agy login --status`）。版本检查仅验证程序可启动。需要用户授权时，可由本人在该环境执行 `login --no-browser`，授权码只在本人终端输入。

## 从 schema v7 升级到 v8

使用 v8 工作树中的部署脚本。只读预检会显示当前库版本、是否需要迁移以及阻断原因。预检使用不可变的主库检查点，后续备份会核对包含 WAL 的实际版本。两者不一致时停止切换。

```sh
scripts/operations/oax-deploy --check --json
scripts/operations/oax-deploy --check --migrate-v7-to-v8 --from "$package" --json
scripts/operations/oax-deploy --migrate-v7-to-v8 --from "$package" --json
```

- `$package` 指向已核验的 v8 候选包目录。第一条命令在 v7 库上会报告 `checks.schema_migration_required=true` 和 `checks.safe_to_apply=false`。第二条命令按迁移条件预检。最后一条命令才会实际部署，需事先确认允许停机、备份和升级。不能同时整理账本或回滚。
- 确认磁盘可容纳在线备份、最终离线备份、临时迁移副本以及 WAL。部署脚本先生成在线备份并停机。所有原在线 Worker 和中枢停稳后，脚本需同时取得数据库生命周期锁和 SQLite 独占锁，才能生成 `database-final.db`。脚本核对完整性并把 SHA-256 写入 `checks.offline_backup_sha256`。
- 脚本通过候选程序的 `schema migrate --db` 升级临时副本，核对成功回显、实际版本、完整性和空的 `worker_operation_receipts` 表。再比对安装标识、Worker、任务、执行尝试和事件总数，以及最新事件序号。确认原服务仍停机且备份和工件哈希未变后，再用 SQLite 备份接口写入停机库并复核。成功收据应包含 `checks.schema_version_before=7`、`checks.schema_version=8` 和 `checks.schema_migrated_offline=true`。
- 副本验证失败时，业务库保持 v7。发布写入失败时，只允许在原独占锁仍有效的范围内用本批离线备份复原。v8 已发布或写入结果不确定时，脚本拒绝自动安装旧工件、回退数据库或按历史 v7 快照回滚。此时保留现场，核对停机名单、库版本、工件和收据后用兼容 v8 的修复版本恢复服务。

## 收据与故障

收据位于 `${XDG_STATE_HOME:-~/.local/state}/openagentx/deploy/<ID>/receipt.json`，备份位于 `${OPENAGENTX_HOME:-~/.openagentx}/deploy-backups/<ID>/`。目录权限 0700，收据与数据库副本 0600。备份包含业务数据，请按生产库标准保护并关注磁盘余量。`--json` 输出完整收据。

通过 `--background` 或受管 cgroup 启动时，由独立用户单元接手。调用方收到 `accepted` 和 `receipt_path` 后应结束当前工作，等收据进入 `succeeded` 或 `failed`。排空、单项服务操作和就绪等待默认各 60 秒，分别用 `--drain-timeout`、`--service-timeout` 和 `--readiness-timeout` 调整。

查看 `steps`、`error`、`rollback` 和 `checks.worker_handoffs`。

- `checks.ready_busy` 表示已在线且可排队，当前不能立即开工。此时用 CLI 和 attach 交叉核验可用性。严格的全员空闲检查仍要求 `can_start_now=true`。
- 部分域恢复失败时退出非零，`checks.worker_failures` 列出原因，保留健康域运行。区分确认停下的 `stopped_agents` 和启动结果尚未核实的 `unverified_agents`。按原名单逐域复核，禁止盲目重启、删锁、手改业务库或重投任务。
- 全局失败或原在线域全部恢复失败时，只有同版本、无新任务、无未知进程且网络写入结果已知，才允许自动全停回滚。人工回滚保留业务库。账本维护失败时，只有写入未重开才能恢复本次离线快照。跨版本切换适用上面的迁移规则。

## 候选包

包根固定包含以下内容；Web 是构建后的 `web/dist` 内容，入口在 `web/assets/app.js`。

```text
package/
  openagentx
  oax-deploy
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
  "schema_version": 8,
  "source_commit": "完整的40位Git提交SHA",
  "files": {
    "openagentx": "完整的64位SHA256",
    "oax-deploy": "完整的64位SHA256",
    "verify_agent_readiness.py": "完整的64位SHA256",
    "web/index.html": "完整的64位SHA256",
    "web/assets/app.js": "完整的64位SHA256"
  }
}
```

清单必须列出除 `manifest.json` 本身外的全部文件。拒绝路径越界、symlink、非当前 UID 文件、不安全目标文件/目录、不完整包、未知根文件及哈希不一致。祖先按根到目标检查：无保护的组/其他用户可写祖先被拒绝；当前 UID 的 `0700` 上层目录已经阻断其他 UID 访问时，其内部当前 UID 所有的 `0775` 祖先可接受。较深处的 `0700` 目录不能补救其上方已可被替换的目录；目标自身权限和 `RequirePrivate` 仍严格检查。不会寻找或覆盖 `oaxops`。候选包要求 schema v8。现存 v7 库按上面的显式迁移步骤升级。
