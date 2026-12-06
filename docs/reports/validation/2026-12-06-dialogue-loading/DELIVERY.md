# 对话载入性能三层优化交付

- 结论：三条实现线已在独立 worktree 并行完成，合流后由独立 Astra/high 验证；源码与隔离候选验收通过。本批未部署、未重启、未清理正式数据库。
- 基线为 `b3c6a7073674e4e9f87f442c095a8c041aac78de`；最终产品变更为 `42378a07d0c396c185455eb74f66f3c580374052`，验证合流 `93e4d7d7e5a8a22881fdb48a69b29fefa1f2f7c7`。此后仅本报告及验证导航变化，最终 main 以本报告所在提交和远端回读为准。
- 主目录在隔离合流前保持原 HEAD，暂存区无差异；`PROJECT_AUDIT_2026-12-06.md` 原字节保留、未加入 Git。未修改冻结 ADR、历史报告、历史 evidence 或历史 SHA256SUMS。

## 交付内容与分工

| 子线 | 独立提交 → 集成提交 | 内容 |
| --- | --- | --- |
| W1 | `8dcd8b7` → `51f7648` | 摘要即时显示，不等 SSE；首屏四条渐进加载；主体/频道内存缓存、终态复用、增量追赶、历史滚动保持、全局待办与频道索引拆分。 |
| W2 | `b78f09a` → `ab70cd4` | `limit=0` 快照、索引定点 UNION 查询、overview 仅当前 Worker、Observe JSON gzip；SSE 完全绕过压缩。 |
| W3 | `86a6e41` → `f8130f2` | 纯续租只更新投影，有意义变化继续记账；Console/Web 低频刷新权威租约；独占离线 `admin compact-journal`。 |
| V | `bfa7b4d` → `93e4d7d` | 最终工件双 umask、真实 HTTPS/Chromium、查询计划、占库拒绝及副本维护独立验证。 |

分支、完整提交、worktree 与后续修复映射见 [summary.json](summary.json)。W1/W2/W3 各自实现，V 未参与产品实现。完整子线证据见 [W1](../../../../web/validation/2026-12-06-dialogue-loading/DELIVERY.md)、[W2](w2/DELIVERY.md)、[W3](w3/DELIVERY.md)、[独立 V](v/DELIVERY.md)。

## 最终候选

证据/工件根为 `/home/sky/.local/state/openagentx/validation/2026-12-06-dialogue-loading/`：

| 工件 | 路径（相对上述根） | SHA-256 |
| --- | --- | --- |
| CLI / daemon / Worker 同一二进制 | `candidate/openagentx` | `0a38235e97a39be6ccb887bfccc0acced59c365a8e0ba0f4bef50661c72c607e` |
| 最终前端 | `candidate/web-steps/assets/app.js` | `9608e13f49e5bb46d7507b0fe0402b6deea3c2ca031dac7a3b6643fce48677c0` |

前端八件清单为 `v/candidate-files-final.json`；旧 `candidate/web` 保留为初轮证据，不是最终待部署版本。主代理从合流 `93e4d7d` 以 `go build -trimpath -buildvcs=false` 重新构建，二进制与独立实测候选逐字 SHA 相同，见 `final-reproduction/proof.json`。

## 验收与性能

- `umask 0002`、`0077` 下 `go test -count=1 ./...`、`go vet ./...`、release 检查、Web test/build、Python oaxops/oaxctl 均退出 0；独立报告列出完整命令、耗时和日志。全仓 Go 在 `be27234` 复验；最后仅步骤提示改动，最终 Web 再做双环境 test/build 与真实浏览器定向复验。
- 真实隔离 daemon + 流式 HTTPS + Chromium（390×844 触控、1280×800 桌面）完成 34 项全路径和最终提示 6 项：首屏、频道缓存、按需步骤、分页/滚动锚、真实 SSE 跨频道任务、caller/viewer 403、离线禁写、退出/换账号/401 缓存清空均通过。
- 同候选通过旧 daemon、新 daemon、原生 SQLite 空闲连接三种占库拒绝；五次纯续租 journal 增长 0，状态/健康切换两次保留两条事件。未削弱 lease、generation、fencing 或权限校验。

以下为相同延迟的隔离夹具单次测量，含登录；总任务 100、目标频道 8 条，旧版实际分 4+4 两批，新版首屏四条一批，不代表公网延迟：

| 指标 | 优化前 | 优化后 |
| --- | --- | --- |
| 手机 / 桌面摘要可见 | 3800 / 4694 ms | 1122 / 1192 ms |
| 最新完整详情前 API 请求 | 16 | 12 |
| 缓存回切终态详情请求 | 8 | 0；下一动画帧已显示，无空白 |
| 单任务详情原始 JSON | 13620 B（60 事件） | 3451 B（快照），减少 74.7% |
| 新快照 gzip 传输 | — | 435 B，相对旧未压缩传输减少 96.8% |
| 186 个真实备份任务查询中位耗时 | 10.120 ms | 0.120 ms；逐行结果与 EXISTS 全部一致 |

串行依赖由 overview→SSE→列表→两批详情缩为摘要仅依赖 overview，完整详情为 overview→列表→单批详情。SSE 未压缩且实时 flush；查询计划消除宽类型扫描及关联子查询。原始 JSON 未达到固定 85% 降幅，具体收益取决于任务内容与事件比例，不把压缩收益冒充事件裁剪收益。

最终候选只在只读备份的新副本上执行确认清理和 VACUUM：

| 指标 | 前 | 后 |
| --- | --- | --- |
| Journal 行数 | 3178528 | 112088 |
| 心跳行数 | 3156181 | 89741 |
| 文件大小 | 1254543360 B | 47558656 B |
| 最高序号 / schema | 3245803 / 7 | 完全一致 |

删除 3066440 条可证明重复的旧心跳；所有业务表（含 sqlite_sequence）与非心跳行哈希一致，integrity_check=ok。预览无持久行变化，锁持续覆盖提交和 VACUUM；新格式有意义心跳不参与旧式去重。使用及失败恢复边界见[离线维护](../../../operations/journal-maintenance.md)。

## 首次失败、保护与交付边界

- 保留首次 umask 夹具权限失败及旧 Worker 心跳计数失败；分别修为显式 0700 与真实 lease/身份/ACK 断言，未放宽生产权限或延长等待掩盖问题。退出缓存竞态由 `5ea20f4` 修复；截图发现懒加载误标“0步”，`42378a0` 改为“展开加载 / 已载入N步”。
- 浏览器夹具的无效健康值、完成时点观察、分页分支竞态等失败均保留并更换精确观测；详见独立 V 报告。第一次维护编排收到 SIGTERM 的来源未明，没有当作通过；同副本预览前后全字段一致，经独立进程确认清理退出 0。JSON tuple/list 比较误差的原始失败同样保留。
- 正式安装双二进制、Web 八件、daemon 与六在线 Worker 的 PID/InvocationID 完全保持，Quote 仍离线；未执行正式环境写操作。正式数据库持续正常心跳写入，因此不声明活库文件字节不变。
- 保护快照发现并发新增 `gemimi @55/%191`、`@55/%193`；全部原 pane 身份/PID 保持。本批未对正式 tmux 执行写操作，也不能从快照证实新增者身份。严格全量 pane 相等检查退出 1 的事实保留，不修改或删除外部窗口凑检查成功。
- 所有原受保护文件哈希一致，未跟踪审计文件保持；测试候选/浏览器脚本进程与 `oaxops-runtime-*` 单元残留为 0。证据为 `final-protection.json`、`protection-assessment.json`。
- 本批采用内存缓存，未实现可选 sessionStorage 对话缓存或批量聚合接口。所有正式切换、正式账本清理和公网性能验收仍需单独授权；源码推送不代表已上线。

## 导航

- [当前架构](../../../ARCHITECTURE.md) · [接口与验收契约](../../../plans/2026-12-06-dialogue-loading.md) · [HTTP API](../../../api/http-client.md) · [验收入口](../../../../scripts/validation/README.md)
- 本目录执行 `sha256sum -c SHA256SUMS`。清单只引用当批静态报告/摘要和不可变私有证据，不引用演进中的仓库源码。
