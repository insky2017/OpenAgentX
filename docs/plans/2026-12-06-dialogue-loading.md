# 对话载入三层优化：接口与验收契约

范围为源码、隔离验证、候选构建与推送；禁止正式安装/服务/库/窗口写入。基线 b3c6a7073674e4e9f87f442c095a8c041aac78de，schema v7。宿主与仓库保护快照在 `~/.local/state/openagentx/validation/2026-12-06-dialogue-loading/before.json`。正式库持续正常写入，核验不把后台自然心跳增长误称为本批污染，也不声称活库字节不变。

## 跨层约定

- `GET /api/observe/v1/tasks/{id}` 未传 limit 保持当前默认 200 和既有分页语义；新增无游标的 `limit=0` 快照，不接受同时携带 after_sequence/before_sequence（400）。负数、超限仍拒绝。
- `limit=0` 不加载事件正文，`events=[]`；保留原 task、messages、run_attempts、review（无验收仍遵循既有省略规则）、snapshot_sequence/live_after_sequence。先固定快照水位，再读投影；两水位均为该快照值。用索引 EXISTS 确定该水位前是否有事件，has_older_events 准确；为真时 history_before_sequence=snapshot_sequence+1，供历史分页从该位置开始。
- 首屏列表 limit=4：终态 succeeded/failed/canceled/uncertain 的初次详情 limit=0，其余 limit=5；默认折叠步骤主动展开时拉 limit=60，再按 before_sequence 分页。后续 after_sequence 仍完整向前补拉并遵守 has_more_live_events，不跳游标。
- 暂不添加可选聚合 API。先实现摘要即时显示、四并发单批首屏、缓存同步呈现和 SWR。缓存只在内存、按登录主体/频道隔离；不引入可选 sessionStorage 对话缓存。logout/换账号/任何401同步清理缓存，旧请求结果不得回写。
- 首屏读取不等待 SSE open，写操作仍遵守当前连接/权限门禁。SSE open 不重复初始全量拉取；跨频道事件使相应缓存失效或更新安全摘要。终态 updated_at 未变不拉详情；空闲预取仅待办/未读频道，节流、有界、可取消。
- 全局待办初始化与频道委派索引分开。普通 runtime/heartbeat SSE 不逐条全量拉 overview；有意义事件合并刷新。心跳静默后，按需/低频刷新权威投影保障租约可观察性，不依赖持久纯续租事件伪保活。
- Observe JSON 可协商 gzip；SSE 路径完全绕过缓冲压缩，Flusher/cursor行为保留。overview 的 workers 只返回每 Agent 最新/当前实例，不因历史上限漏掉当前 Worker。
- 心跳在原事务更新 lease、时间与投影；仅确认纯续租无状态/健康/网络变化时不追加事件。有意义变化仍留事件。核对 Console/Web 的在线状态不会因静默续租误掉线。
- 维护命令 `openagentx admin compact-journal [--db PATH] [--confirm] [--vacuum] [--json]`：默认预览，confirm 才删，vacuum 要 confirm。只打开现存 schema v7，不建库/迁移。必须可靠排除正在连接/使用此库的控制中枢与并发维护，不能仅依赖 BEGIN IMMEDIATE（WAL 下不等于 daemon 离线）。证明不了则拒绝。
- 清理只能删可证明重复的 worker_instance/worker.heartbeat；保留每实例注册/首条/最新锚点、全部有意义转换和不明 payload。保留全局最大 sequence；全部非纯心跳行原字节保留。只在隔离库/只读备份副本上验证。

## 分工与合流

W1 只改 web/ 与本批 web 子报告；W2 改 internal/api/、sqlite/observe_*；W3 改 controlplane、SQLite 心跳/维护路径、CLI admin；新 DB 生命周期锁若必须涉及 repository.go/cmd 由 W3 独占并说明。主代理协调其余文档、基准与合流。各线独立提交，不动 main、不推送、不操作正式入口。合流后独立 V 验证最终源码/工件。

验收包括双 umask 全仓 Go test/vet、release、Web test/build、oaxops/oaxctl 测试；真实隔离 HTTPS/Chromium；查询计划/耗时、JSON/gzip体积、首屏与切换请求/帧时间、连续静默心跳、维护拒绝/水位/非心跳一致性/磁盘回收。实际数值如实记录，不将0ms视为硬件计时保证。历史报告/ADR/根审计文件保持原字节。
