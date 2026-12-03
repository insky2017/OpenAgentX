# 必要优化两批交付

## 约定与基线

- 本批基于 `876b06c`，A 收敛上下文、计划、测试角色与部署目录，B 完成手机端审批、等待和断网草稿闭环。分别在独立工作树实施，主工作树合入后统一检查。
- 正式运行基线为 schema v7、产品 `b71803e`，已安装 CLI SHA-256 为 `5c086066c89f4104357bd7b9b784625f0bcf493472e40f404f67df5d30b77452`。本批 Go 变更限夹具路径；正式更新限 Web 静态资源。
- 正式 daemon 与六个在线 Worker 不重启，原 thread/pane 保持；Quote 保持离线。审批、取消等写操作只在隔离 v7 验证，不向业务域创建测试任务。
- 既有冻结 ADR、报告 evidence、SHA256SUMS 和 docs/design 原样保护。不实施 CLI 合并、大拆入口、初始化向导、扫码登录或 ask 自动升级写任务。

## 合入与验收

- A 以 `914362e` 合入。AGENTS 为 4982 字节，23 条核心规则保留；历史流水全文迁入 RELEASE-HISTORY，85 份计划与 3 份账本归档。四个冻结文档依赖的旧路径保留定位页，原来的未完成状态仍明示。三个测试身份归入 testdata，四个现行 systemd 单元归入 user，两个旧模板仅作历史参考。[A 交付](../2026-12-03-necessary-batch-a/DELIVERY.md)
- B 以 `73ada17` 合入。置顶审批卡提供提交、成功及冲突反馈；补充、运行阶段和停止状态有明确提示，已取消任务不再提供旧结果验收。隔离 v7 与真实 Chromium 的 390×844、1440×900 七组流程通过，含断网期间事件补拉、禁止自动重放、双频道草稿和迟到回执。[B 交付与独立摘要](../2026-12-03-mobile-closure/DELIVERY.md)
- main 重新执行 Web 测试和构建，23 项状态测试及 PWA 检查通过；八件产物与独立验收候选一致。`go vet ./...`、`./scripts/check-legacy-control-paths.sh --release`、模板校验和 `git diff --check` 通过。
- `go test ./...` 已执行，未全绿。仍复现既有 `TestIsolatedDefaultProfileWorkflowShowsTaskProgressAndKeepsWorkerResident` 的 `review detail did not refresh`，本批未更改该 Console 路径。初轮另外四个权限负向夹具受执行环境 `umask=077` 影响，预期 0644 实际成为 0600；仅对测试子进程使用 0022 后，fleet CLI、fleet 与 Runtime network 三包复验通过，产品安全检查未放宽。[既有 Console 跟进](../2026-12-01-cli-status/DELIVERY.md#console-验收详情刷新)

## 正式静态资源与连续性

- 使用原子目录交换更新 `~/.openagentx/web`。正式目录及回环 HTTP 的八个资源均与已验候选 SHA 相同；匿名总览 API 仍返回 401。旧静态目录保存在本机 `run-xwjcfeln/web-before/`，本批未替换 CLI 或重启服务。
- daemon 和七个 Worker unit 的 PID、InvocationID、启动时刻及状态与基线一致；六个在线域均通过 CLI 和 attach 的“可开始工作”门禁，quote-service 保持离线。七个原 thread、配置摘要和现场 11 个受管 pane 保持。实际进程 exe 本轮受内核读权限限制，连续性依据 systemd 身份字段；已安装 CLI 哈希仍为 `5c086066…`，正式 schema 仍为 7。
- 6716 个基线受保护文件无变化，包含九份冻结 ADR、全部既有 evidence、校验清单及 docs/design。合入后检查 2187 个受版本管理 Markdown 相对文件链接，失效为零。原报告证据未移动，Git 历史未重写。

本轮使用确定性 Runtime 验证真实协议和浏览器交互；实体手机软键盘、系统级 PWA 安装和生产业务写操作不在本次验收范围。336h 登录期限实测通过，未改动的 288h 续期阈值沿用既有 HTTPS 验收。

[主会话检查摘要](checks.json) · [正式安装与连续性](production.json) · [本批校验清单](SHA256SUMS)。原始记录保存在 `/home/sky/.local/state/openagentx/validation/2026-12-03-necessary-batches/`，根基线和主会话日志位于 `run-xwjcfeln/`，截图及浏览器记录位于 `independent/evidence/`。
