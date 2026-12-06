# W1：确定性发布工具定向交付

- 实现提交 `a92d22038266375ae4ff54715f47b2d9ddabadc8`，隔离基线 `42765c3`。交付单文件工具、进程夹具/独立适配器及操作文档；未修改正式环境、main、历史证据或冻结 ADR。
- 纯读 check、全分页排空、Web 原子交换零重启、daemon-only 原 Worker PID 不变、原在线逐个滚动、坏候选恢复、压缩失败恢复、历史回滚保留后续业务数据均有定向证据；新工作竞态阻塞切换或回滚。
- 15 项全组在 `0077`、`0022` 各通过；最终安全增量 3 项复验通过，覆盖数据库恢复、可导出适配器 PID/start_ticks/pidfd 安全及服务 ExecStart 安装绑定。最终文件有 17 个唯一用例，早期 15 项不表述为最终提交的 17 项全量验证。
- 真实隔离 Codex 0.174.0 app-server 的 `initialize` / `thread/loaded/list` 实测通过：空 thread 判 idle，未创建 thread 或启动模型。官方私有 Unix socket 别名按同 UID、0700 父目录、0600 目标及 peer UID 核验；候选/安装 symlink 仍拒绝。
- 原始日志、协议快照及首次失败说明位于 `/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w1`。summary 列路径与哈希；SHA256SUMS 只含本批静态报告与不可变证据。

## 验收边界与首次失败

夹具的 HTTP/WS/CLI 模拟协议边界，进程编排、目录交换、SQLite backup/VACUUM、恢复及文件效果真实执行，不能据此宣称真实 OpenAgentX 调度端到端通过。官方 Runtime 探针是真实隔离 app-server，仅查元数据。未执行本机 oaxops、未创建宿主临时服务、未访问正式任务写 API。

初次夹具因容器祖先 UID 映射、受管 cgroup 自动脱离、夹具缺官方 readiness reason 失败；修正后复验通过。官方 socket 两次初探被 symlink 校验拒绝，改用更小 stat 检查定位私有别名后，严格校验兼容并实际握手通过。无测试超时；细节在 first-failures.json，没有将失败阶段标为成功。

仍无组织级/原生前台全局冻结，收据明确 admission_fence=false。破坏动作及恢复前再次核验；新工作或未知状态阻塞恢复，保留非零失败回执。历史 rollback 不回退业务数据库；本次维护重新开放写服务后也不盲盖旧快照。

## 下一步

- 主代理合流，独立 V 在最终候选上核验真实 daemon/Worker、坏候选、Busy、在线/离线名单、后台执行及 1.25GB 副本压缩。
- 正式部署须另外执行运行工件核验；W1 未部署。
