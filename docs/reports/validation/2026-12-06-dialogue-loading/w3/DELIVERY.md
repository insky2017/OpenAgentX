# W3 心跳静默与离线日志压缩

- 源码提交 `86a6e41`；独立工作树提交，不推送、不部署。正式库只读备份由主代理准备，本子任务仅只读检查该备份，并在另份副本执行清理。
- 原事务继续更新 Worker、Backend、关联 RunAttempt 的租约与时间；纯续租不追加事件。首心跳、状态/健康变化、租约或令牌期限倒退、时钟倒退、网络应用变化仍追加事件；保留原 guards、generation、fencing、lease 校验。新有意义心跳带 `heartbeat_format=2`，不适用旧格式去重。
- Console 每 15 秒、单请求、5 秒超时读取权威 Attach；只合并同实例/代次/状态/健康且非陈旧的心跳、租约时间。事件游标、任务状态、草稿和滚动不变；epoch/follow 切换释放旧 pending，旧回包不能覆盖新请求。
- `openagentx admin compact-journal [--db PATH] [--confirm] [--vacuum] [--json]` 默认离线预览，确认才删，VACUUM 须确认。只接受现存 schema 7、单链接普通文件、有效 UID 归属、安全父目录及仍有效的初始本机 owner；不迁移、不建库、不停止服务、不删除锁。
- 常规仓库与旧维护入口持共享生命周期锁；压缩持独占锁，并在首次数据库读取前取 SQLite EXCLUSIVE 持续锁。真实双进程验证：没有新生命周期锁的旧式 SQLite 空闲 WAL 连接也会阻止维护；维护跨提交和 VACUUM 后仍阻止旧式 reader 进入。
- 真实备份副本清理 3,066,440 条重复心跳，事件数 3,178,528 → 112,088，保留心跳 89,741；文件 1,254,543,360 → 47,558,656 字节，回收 1,206,984,704 字节。全部业务表与非心跳行的逐行摘要一致，最大 sequence 3,245,803 不变，完整性检查为 `ok`。最终提交二进制复查剩余候选为 0。

## 清理判定与安全边界

只识别旧正式协议恰好 `status` / `backend_health` 两键的合法 JSON，拒绝重复键、缺键、未知键及空/不完整健康表。必须匹配现存实例注册、actor、组织和已注册 Backend。按全局事件扫描，同实例同状态且时间严格递增的连续段仅删除中间项，保留段首段末；任何非心跳事件、未知或异常心跳均截断全部候选段。全局最大 sequence 额外保护。

成功旧心跳经过事务内身份、generation、fencing 与未过期租约校验；网络变化会在同事务写入独立网络事件。上述协议不变量与事件屏障是判定依据，`<30s` 仅是额外保守筛选，不能单独证明历史租约。非正式嵌入方自定义、改变租约语义不属于旧正式协议的证明范围。新格式有意义转换全部保留。

预览不修改持久业务/日志行，但会使用生命周期旁文件和 SQLite 的锁/临时文件。清理在单事务内临时移除并原样恢复 append-only 删除触发器；故障回滚覆盖删除与 DDL。提交后 VACUUM 若失败，CLI 明示清理已提交并返回非零，不把空间回收失败报为完整成功。

## 验证

- `go test ./internal/persistence/sqlite ./internal/controlplane ./internal/cli/admin ./internal/cli/console ./internal/consolemodel ./cmd/openagentx -count=1`：六包通过。
- 最新定向：静默连续续租、首次/状态/健康/租约变化、网络应用事件及幂等重放、过期拒绝、预览/回滚/触发器恢复、旧进程 WAL 占用拒绝、并发维护、提交/VACUUM 后仍独占、缺文件/不安全权限/符号链接/schema 6 拒绝、Console epoch/草稿/游标保护通过。
- 最新 CLI/admin 与顶层命令整包测试、相关六包 `go vet` 通过。
- 两阶段副本独立读取所有业务表、非心跳原始列并做确定性长度编码 SHA-256；`before.json`、`after.json`、`copy-verification.json` 记录行数与摘要，无正文或凭据。
- 首次失败仅涉及新增测试和本会话工具链：PATH 未含 Go；新增测试误用不存在的 Backend 常量；新增断言误把配置为 60 秒的测试租约写成 30 秒。均修正后定向及整包通过，未把首次失败隐藏为首跑通过。

原始证据：`/home/sky/.local/state/openagentx/validation/2026-12-06-dialogue-loading/w3/`。大副本清理使用提交前工件 `openagentx-compaction-tested`，压缩实现与 `86a6e41` 相同；最终提交工件 `openagentx-86a6e41` 复查幂等性，两者 SHA-256 见 `summary.json`。最终合流工件的独立端到端复验由 V 承担。

## 下一步

- 主代理合流本源码与其他两线，由 V 对最终候选重复真实 daemon 占库拒绝及副本清理验证。
- 本子任务未执行正式切换、线上维护或新增长驻 PTY 验证；不将 Console 状态机/TUI 测试等同于实际生产终端验收。
