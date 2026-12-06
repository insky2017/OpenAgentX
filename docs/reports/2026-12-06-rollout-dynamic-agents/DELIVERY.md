# 确定性发布与动态领域负责人交付

- 源码、候选构建及独立隔离验收完成；本批没有正式部署。正式运行基线仍为产品 `a366f2d`、schema v7。
- 三条独立工作树实现发布工具、控制面/CLI、Web/总指挥；未参与实现的验证代理独立验收并提交报告。
- 最终候选为 `candidate06`。双 umask 全量门禁有完整退出码证据；未变化的输入与相同工件复用已通过记录，修改后的发布工具重新完整验证。
- 正式 `--check` 只读检查退出 0，工件、服务归属和运行 SHA 校验通过；当前 OpenAgentX 会话仍 active，`safe_to_apply=false`。本批没有停止服务或解除此阻塞。

## 结果与使用入口

`oax-rollout` 提供 check、Web 独立替换、daemon-only、全量逐域滚动、历史工件回滚、离线账本压缩。原在线名单决定恢复范围，原离线领域不启动；失败保留非零退出与独立回滚结果。候选完整性、实际进程工件、正式任务/Runtime 排空、备份和正式就绪验证均参与判断。详见[发布运维说明](../../operations/rollout.md)。

`openagentx agent create` 在私有 workers 目录生成职责、身份、Runtime、环境和 fleet 配置，经本机 human owner UDS 接口热注册；`--start` 启动新增 Worker，`--open` 初始化并打开其官方前台。`agent list --json` 返回实时工作区、职责摘要、能力与就绪状态。无需重启控制中枢或既有负责人。Web 从 SSE 更新频道及职责摘要；总指挥按实时目录发现和路由，新建身份仍须用户确认后由本机 owner 执行。

实现定位：`scripts/operations/oax-rollout`、`internal/cli/fleet/`、`internal/controlplane/`、`internal/persistence/sqlite/`、`internal/api/`、`web/src/`、`agents/orchestrator/ROLE.md`。使用入口见[主说明](../../../README.md)，协议与权限细节见[W2 交付](w2/DELIVERY.md)，最终实证见[独立验收](verification/DELIVERY.md)。schema 保持 v7。

## 最终工件与源码对应

私有批次目录：`/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents`，候选位于其中 `candidate06/`。

- 候选源码：`0676c2bf3dda3e45ae7aedb206af1ea2b1568ffb`。
- 候选源码树：`974d18cf877bfe87eab2fa342d3e0fe76e3f2912`。
- 后续合入的变化仅为两个隔离验证脚本及文档/报告，产品构建输入未变；本批只交这一份最终候选，不以旧构建代验。
- 构建命令、11 项工件完整哈希见 `candidate06-build.json` 与候选 `manifest.json`；精确复用证明见 `v/final-candidate06-verification.json`。

| 工件 | SHA-256 |
| --- | --- |
| openagentx | `8ab476a3914fe491e734e85e35b7cdfbfb7207972360d84d991944fd500f64ac` |
| oax-rollout | `f5f591cc10b68343122879baa11f78890d64121f1390f1e53a926e3bd6997b47` |
| Web app.js | `729eac7bbc57855d3cb43a75792e792403c8d6877baab57aaffea431af87c226` |
| manifest.json | `7d6da175780a6413b0f36c13a38e9aac7862032b09924c0f66ebb00fadde65c2` |

## 验收结论

| 关卡 | 实际结果与证据 |
| --- | --- |
| 双 umask 全量门禁 | `0002` / `0077` 均通过 Go 全仓测试、vet、release、Web test/build、oaxops、oaxctl；12 项按精确相同输入/字节复用 `v/final-matrix03`。最终 release 与 rollout 在 `v/final-matrix06` 重跑，4 项退出 0，rollout 每种 umask 42 项。 |
| 全模式真实发布 | `v/final-rollout07` 通过 check、busy 拒绝、Web/历史回滚、旧到新 apply、新到新 daemon-only、坏候选自动恢复及后续真实任务。实际模拟既有 CLI 0775、Web 0775/0664；新到新 daemon-only 保持原 Worker PID/instance/generation。 |
| 大库压缩与故障恢复 | `v/final-compact07` 19 项通过。只读备份的隔离副本由 1,254,543,360 降至 47,558,656 字节；删除 3,066,440 条冗余心跳，维护前后最大水位同为 3,245,809，16 业务表及非心跳事件摘要不变。真正压缩后注入失败，恢复本次停服最终快照成功。 |
| 在线 Worker 压缩 | `v/final-compact-live04` 通过；显式受管操作者 thread、正式 release、generation 1→2、网络绑定当前代 applied、原 thread/Task/Run 保持、后续真实任务成功；原离线域未启动。 |
| 动态注册与真实浏览器 | `v/final-dynamic03` 48 项与 23 个 Chromium 断言通过，最终 CLI/Web 同字节复用。桌面 1280×800、手机 390×844 保持页面打开，经 SSE 出现随机新领域及摘要；daemon 和原总指挥进程/thread 不变。 |
| 动态路由与前台 | 常驻总指挥实际调用 `agent list --json` 按职责发现当轮新领域，完成 dispatch 与 ask。隔离 PTY/tmux 验证 create --open、重开、重启后重开；首次空 thread 持久化不新增 Task/Run/模型调用，后续任务复用该 thread。 |
| 权限拒绝 | caller、viewer、operator、agent-kind owner 及 TCP owner 注册均 403；显式坏凭据 401，不降级为本机权限。 |
| 清理 | 全部流程 cleanup 退出 0；307 个本批已知 tmux socket 与 30 个 supervisor 身份均无活实例，未清理正式或批前资源。 |

真实依赖包括 CLI、HTTPS 控制面、SQLite、Worker、官方 Codex 0.174.0、真实工具执行及 Chromium；仅模型上游使用确定性本机 Responses 服务。服务编排使用隔离真实进程适配器，未将其冒充宿主 systemd 自动重启行为。具体 task/run/thread/turn、命令退出码、截图和首失记录见独立验收与私有 `v/evidence-index.json`。

## 正式只读预检与保护

最终只读证据为 `host-check06-host/{invocation.json,stdout.json,stderr.log}`：退出 0，`status=succeeded`、`package_valid=true`、`service_bindings_verified=true`、`installed_matches_running=true`、schema v7。六个原在线域为 identity-service、oneaxe-voice、openagentx、orchestrator、pay-service、rhythm；Quote 保持离线。

当前受管工具的用户命名空间无法读取正式 daemon 的 `/proc/<pid>/exe`，原失败记录留在 `host-check06/`。最终用显式 `systemd-run --user --collect` 临时单元仅执行同一候选的 `--check`，在正常 host owner 上下文核实实际进程 SHA；未放宽校验、未改变正式权限。单元退出后清单为空。此前旧候选对既有 Web/CLI 权限误拒记录保留在 `host-check04/`、`host-check05/`，已由最终隔离权限用例覆盖。

`before.json` 与 `after-prepublication.json` 对照确认：已安装 CLI/Guardian/Web、daemon 与六个 Worker PID/InvocationID、正式 OAX window/pane/PID 均未改变；冻结 ADR、既有历史报告/清单、原未跟踪 `PROJECT_AUDIT_2026-12-06.md` 原样。正式库只读连接检查 schema/inode，本批未写；正常业务心跳持续发生，因此不以活动库文件字节不变冒充零写证明。无新增残留测试单元或 tmux 服务。

## 已知边界与首次失败

- 当前没有全局维护准入冻结，收据明确 `admission_fence=false`。破坏步骤前复查排空；若新任务进入或状态未知，停止并保留现场，回滚也可能安全拒绝。不能承诺所有前台/活跃 Run 无损。
- 首次旧工件升级必须走 apply（可合并 compact）。旧进程不会因磁盘替换获得新版的优雅长轮询结束逻辑；同 Worker PID 的 daemon-only 仅在新到新隔离切换验证。
- 真实进程适配器未覆盖宿主 systemd 的全部 `Restart=on-failure` / activating 竞态；首次正式上线应有人值守，未知状态交 Guardian 处理，不增加强杀或重放路径。AGY 未做真实后端 E2E。
- 首次失败与修复包括空 thread 持久化、只读 API 权限、备份私有权限、租约交接、正式网络 CAS、受管操作者停服、坏候选 Runtime 退出窗口；旧失败证据保留。早期 tmux 夹具触发的 92 次宿主命令尝试全部被 guard 拒绝，后来隔离配置修正。并行负载性能超限未放宽阈值，最终串行双 Go 全绿；一次 Console 超时未完全归因，作为复发跟踪项。

## 后续正式上线命令（本批未执行）

本轮结束、writer 释放且所有任务/原生 turn 空闲后，在本机 owner 登录终端执行：

```sh
candidate_dir=/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/candidate06
"$candidate_dir/oax-rollout" --from "$candidate_dir" \
  --home /home/sky/.openagentx --bin-dir /home/sky/.local/bin \
  --apply --compact-journal --background \
  --drain-timeout 10m --readiness-timeout 2m --json
```

`accepted` 只说明已交给独立单元，最终以返回的 `receipt_path` 中 `status=succeeded` 和正式就绪回执为准。当前只读检查的唯一阻塞为 openagentx Runtime active，本轮不绕过它、不使用 `--force`。最终 Git 推送完整 SHA 与远端回读另存私有 `publication.json`，避免报告自引用提交哈希。
