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
2. 在 `~/.openagentx/deploy.lock` 上互斥。冻结原在线名单，经正式接口检查任务、执行和会话，空闲后才备份工件和 SQLite 并开始关闭。Codex 核对原生线程。AGY 按任务启动进程，另以只读方式核对当前代次的 `agy-batch` 登记、会话与用户服务 cgroup，只有组内仅剩 Worker 主进程且没有子组时才通过。无法确认执行底座或会话发生变化时停止切换。没有全局接单冻结，关键操作前再次检查。收到新工作会阻止后续切换或自动恢复。
3. 对原在线 Worker 执行 `openagentx agent pause`。等待旧租约离线、服务停止、进程退出，随后停止中枢。确认用户服务组清空、控制套接字无人监听后替换 CLI、Web、部署和验收工具。相同版本也执行完整重启。
4. 先启动中枢并验证 Unix API 和本机 HTTP，再启动原在线 Worker。核对新实例、新代际、原会话、网络绑定、CLI 与 attach 就绪状态、进程二进制与磁盘摘要。核对 HTTP 实际返回的首页和 app.js。原离线领域保持离线。
5. 独立 Codex daemon、手机会话和 tmux 不在启停范围。共享模式核对原对端 PID 和绑定线程。原网络选择已应用到新代际时直接验证。需重新应用时只支持既有 inherit/direct，经正式测试和发布接口处理。结果不确定时停止操作并保留现场。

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

部署失败返回非零。看 `steps`、`error`、`rollback`、`checks.worker_handoffs` 和 `stopped_agents`。暂停中断时只恢复已确认停止的实例。安装后失败需确认无新任务、无未知进程，才全停并恢复旧工件。人工回滚只接受同版本数据库的工件备份，保留业务库。账本维护失败时，只有写入未重开才能恢复本次离线快照。跨版本切换适用上面的迁移规则。恢复受阻时先核对现场与原名单，避免在部分离线时重新推断目标。禁止删锁、手改业务库或强行重投任务。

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
