# W2 对话载入优化交付

- 范围：Observe 任务快照、SQLite 事件读取与 overview Worker 投影、Observe JSON gzip。基线 `b3c6a7073674e4e9f87f442c095a8c041aac78de`；本批源码 `internal/` Git tree `cc4cb4946567e5b156d429c74509c4f8a818ca6b`。schema v7 不变。
- `limit=0` 在读投影前固定水位，以覆盖索引 EXISTS 判断历史；不读取事件正文，`events=[]`，两水位相同。历史存在时 `history_before_sequence=snapshot_sequence+1`；携带任意 after/before 参数（含空值）返回 400。未传 limit 的 200 默认值、1..499 分页及安全投影保持。
- Before/Range 使用任务分支与任务 Run 索引驱动的 `UNION ALL`，事件查询精确到 aggregate 与 sequence。隔离多 Run 混合事件测试覆盖正序、before/after 独占、through 包含、空页与上限；生产备份 186 个任务的 limit=6 完整行比较全部一致，EXISTS 判断一致。
- overview 使用专属 `ListLatestWorkers`，每 Agent 只取最大 generation；原 `ListWorkers` 语义保留。151 个实例的隔离用例证明安静 Agent 不再被其他 Agent 的历史挤出；readiness 使用最新 Worker 及其后端。
- gzip 仅作用于 Observe JSON，支持明确编码、大小写、权重和 wildcard；明确 gzip q=0 优先于 wildcard，非法权重保守拒压缩，保留 Vary，移除旧 Content-Length。真实 HTTP 测试验证解压前后投影与 review 相同、未认证仍拒绝、不泄露 fencing/execution 字段。SSE 完全接收原 writer；真实 HTTP 在连接未关闭时读到首帧，保留 Flusher。
- `go test ./internal/api/... ./internal/persistence/sqlite -count=1` 与对应 `go vet` 退出 0。Go 1.22.4。冻结 ADR、计划及 AGENTS.md 与基线无 diff；没有服务、正式库、正式二进制、Web、skills 或 pane 操作。

## 性能与证据

| Go 只读备份基准（每项 10 次） | 旧查询 | 新查询 |
| --- | ---: | ---: |
| 历史页，limit=6 | 6.668 ms | 0.230 ms |
| 前向页，limit=6 | 7.054 ms | 0.247 ms |
| 快照 EXISTS | — | 0.0479 ms |

- 基准直接用 `mode=ro,immutable=1` 打开主代理提供的备份，没有调用可能迁移的 `Repository.Open`。选取最新有 Run 的一个任务；结果受缓存和查询顺序影响，不能等同浏览器整页耗时。另有 Python SQLite 3.45.1 全部 186 个任务等价交叉检查。
- 生产计划：旧分支存在 `aggregate_type=?` 范围扫描与关联 Run EXISTS；新分支为 `idx_run_attempts_task (task_id=?)` 与 `idx_event_journal_aggregate (aggregate_type=? AND aggregate_id=? AND sequence...)`；EXISTS 使用覆盖索引。多 Run 归并仍对该任务匹配事件排序。
- 原始证据目录：`/home/sky/.local/state/openagentx/validation/2026-12-06-dialogue-loading/w2/`。`summary.json` 列命令、退出码、数值、路径与 SHA-256；本目录执行 `sha256sum -c SHA256SUMS` 可核验静态报告及不可变证据。
- 验证命令初次执行因非交互 PATH 缺少 Go 退出 127，改用 `/home/sky/tools/go/bin` 后完成。首次清单校验误在仓库根执行未找到文件，随后在报告目录核验。没有测试断言失败或测试超时；初轮与固定顺序复验 benchmark 分别保留。

## 下一步

- 合流 W1/W3 后由 V 做双 umask 全仓、release、真实 HTTPS/Chromium、重连与整体请求/帧时间验证。本批没有把 HTTP 组件测试称为浏览器或真实 Runtime 验收。
- 本批源码未部署、未推送；按主代理合流策略处理候选提交。
