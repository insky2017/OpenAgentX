# 本机 Worker 换代网络复验与领单保护

本批只交付源码和隔离候选，未上线。起点 `71fd336ccfb0bc6089b5ba5f3114f6ef7c816427`，合流源码 `42f1f80699f62daa8c6861738ca71ecf98ac7924`，Git tree `7260017f0732d107813d6d1e00b10bf33738ec83`，schema 8 不变。

## 行为与边界

- 新旧 Worker 均须有本机身份核验记录，原实例已离线，当前代次更高。只复验已生效且版本一致的 `inherit` / `direct`。不再对比旧执行文件、主机启动编号、网卡、路由和证书目录指纹。删除逐域开关 `--recover-inherit`，已有服务参数若包含此项，切换时须移除。
- 新 Worker 按当前登记的执行文件、协议、实际进程网络环境和限时 HTTP HEAD 探测。探测不传模型凭据、不发模型任务。出口可达不代表模型授权或推理一定成功。当前代内执行文件被替换仍须重新登记。共享 Codex 使用已核验对端进程的环境，不能改写共享进程的网络。无法证实实际出口的执行底座（如 CodeBuddy、隐式 graft 代理）保持未就绪，需管理员核查。命名配置仍走显式密钥流程。
- 控制中枢在同一事务核对身份、租约、代次、fencing、原策略及版本，更新当前绑定和后端网络快照并记审计。失败保留原绑定并按 15、30、60、120、240、300 秒退避。Worker 收到成功回执后唤醒领单，控制中枢再按当前可用后端过滤业务邮件。期间控制指令可达。管理员改绑优先，手动 `agent resume` 保留。
- `agent status` / `resume` 文本只展示一次当前进度，必要时跨页查找此前完结任务，无结果时提示“暂无已完成结果”。JSON 仍返回原来的当前 Run 和最新 Task。
- 仓库在 `0d872da` 已将 `oax-rollout` 替换为 `oax-deploy`。本次沿用现行包格式和测试名。发布工具遇到 `NETWORK_REVALIDATING` 等待同一新实例，复验已生效时跳过重复发布，超时或并发改绑时停止该域处理。

## 隔离实测

本机证据根目录 `~/.local/state/openagentx/validation/2026-12-26-network-recheck/`。候选清单见 [candidate.json](candidate.json)，核验命令及日志摘要见 [checks.json](checks.json)。

- `final-e2e/result.json` 使用候选 CLI、控制中枢、SQLite、Worker 和真实私有 Codex 0.180.0。回环服务模拟出口和 Responses，替换启动器使登记的执行文件 SHA 改变，未实装两个 Codex 版本。仅第一代显式初始化网络。第一代崩溃失租后，第二代自动应用原策略，审计序号 29 记录身份变化。第三代连续两次失败，审计序号 47、50、52 对应失败、失败、成功。三代绑定版本保持 1，三个任务各执行一次，沿用同一会话。
- 第三代故障窗口 30.032 秒，16 次心跳成功，业务尝试、领取事件、Run 和 HTTP 422 均为 0。出口响应 503、503、401，间隔 15.069、30.065 秒。恢复后 `task-38d7d3ef-72f1-438c-85c2-727596881075` 仅领取一次，`run-27b4272b-9b78-4353-a992-c34a078c07aa` 成功。另观察到两次 claim HTTP 409，原始记录未区分代次，不能据此认定具体来源。
- 同一候选另用隔离脚本 `direct.py` 将第一代模式设为 `direct` 并记录请求所属实例和错误码。`direct-e2e/result.json` 显示三代均为 `direct` 且版本保持 1，故障期间 30.036 秒零领取、零 Run、零 422，随后只执行一次。`direct-e2e/worker-http.json` 的两条 409 均来自已离线的第二代，错误码 `FENCING_REJECTED`，第三代无此错误。
- `restart-evidence-2/result.json` 在五代真实进程中验证正常退出、异常失租与 NO_PROXY 变化，新实例从失租离线后启动到就绪约 2.008 秒，未派模型任务。另见 `real-codex.log` 的私有与共享执行底座检查。
- `merged-race.log` 覆盖 `TestNetworkRecoveryAfterLeaseLoss`、`TestInheritRevalidationFencingCASAuditAndRollback`、`TestAppliedNamedProfileCannotCrossGenerationOnHeartbeat`、`TestUnboundBackendBlocksMailboxWorkButAllowsControl`、`TestNetworkRecheckBackoffAndStaleAckRetainAdmissionHold`、`TestAgentStatusShowsCurrentProgressOnce` 等。发布工具由 `test_worker_revalidation_avoids_second_publication` 等覆盖。

## 首次失败与复验

- `base-1` 在原基线复现换代后 60 秒未重新探测。`trial-e2e` 最初误把三个独立任务的会话绑定当成一行，改为逐任务核对且校验共享会话标识。
- 首轮 Go 两个集成夹具未让后台实际收到网络应用回执。改为真实测试与发布后复验通过。原始 `oaxops` 测试在宿主网络命名空间读取 Unix 套接字清单超时，改用 `bwrap --unshare-net` 隔离执行。首轮总控拆分后中断，保留原日志，以下结果以各子命令实际退出码为准。
- 独立核验记录 `netverify-summary.json`。两种 umask 下各 7 项全部退出 0。Go 全量各 44 包通过、8 包无测试，vet 无告警，发布检查各 13 项 CLEAN，Web 各 26 + 7 项及 PWA，oaxops 11 项，oax-deploy 55 项，oaxctl 9 项。Go、vet 与发布检查在最终源码上执行。并行期间 0077 Python 组的总控因 HEAD 变化退出 1，子命令均成功，已核对 Web、Python、发布工具与所用离线迁移输入无差异。
- 已比对本批前后控制中枢和 11 个 Worker 的 PID、InvocationID、安装文件和 Web 摘要，`baseline.json` 与 `after.json` 相同。未操作正式数据库。冻结 ADR、旧报告、历史校验单及未跟踪的审计文档均未修改。本地 main 起点比 origin/main 领先 49 个提交，本批沿用该历史。
