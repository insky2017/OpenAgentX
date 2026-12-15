# 2026-12-15 执行与回执可靠性验收

## 交付范围

- [行为与边界](../../../plans/2026-12-15-reliability.md)覆盖执行确认、超时与写回执、网络代次、MCP、取消与续办、原会话交接。生产代码截止 `4d850abae221286a047d7b05556caf506179bcff`，Git 树 `3aa3f10407196ab38eaa53e28af1ee6ad0aae7e5`。后续只改说明与本报告。
- 私有证据根目录为 `~/.local/state/openagentx/validation/2026-12-15-reliability/`。下文工件、日志、测试任务均属隔离环境。各文件摘要见 [summary.json](summary.json)。正式安装另列。
- 使用 `scripts/operations/oax-deploy` 的构建及包校验生成 `candidate-review/`。其中 `openagentx` 的 SHA-256 为 `1f8fa7f1ecdc2a9e7bd2ea288e7e092a1baa7cefec69118a89d21c0fdc576b47`，`manifest.json` 为 `d5a82430a34339b95d3c43f155b6e9b292fb05ec29fb34fad7f7000e75b9b2f4`。本批没有把候选安装到正式环境。

## 同一候选的真实隔离路径

| 路径 | 已核实的效果 | 证据 |
| --- | --- | --- |
| HTTPS、Chromium、官方 Python MCP 客户端、真实 Codex 和本地确定性模型 | 26 项检查。两客户端看见同一 Run 正在执行。检查了运行中取消、授权撤销、接力、断网重连与去重 | `https4/result.json` |
| 进度时延 | 20 个独立轮次。事件时间戳至 MCP 读回 P95 为 52.159 ms，模型收到请求至读回 P95 为 27.933 ms。两个起点不同 | `latency3/result.json` |
| 本地网络继承 | 前三代正常，失租后第四代约 22.07 秒恢复。第五代更改环境后未放行。使用真实中枢、Worker、Codex 和回环探针，模型任务 0 | `network/run5/result.json` |
| 本机本人确认与原线程 | 官方共享后台 17 项、独立后台 13 项。真实 PTY、CLI、Worker 与 Codex，服务管理用隔离夹具。共享写者须证实同一宿主且空闲，独立写者须释放 | `joinreview-shared.json`、`joinreview-dedicated.json` |
| v7 到 v8 | 用基线 `90dca12` 初始化新库并完成一单。在线迁移和静默升级均被拒绝。离线备份、迁移副本、六张历史表逐表摘要、外键、水位和备份哈希通过。新 `ask` 沿用旧绑定且只记一次执行确认 | `schema-real.py`、`schema-real5.json` |

跨客户端样本为 `task-bb87049c-9513-4446-abac-8b0ca7ae161f` / `run-60276a1b-3ca7-47e3-8bfd-b6ede44a0fca`。迁移后的新任务为 `task-94d04cb5-dac6-44e8-b86d-2b9611951204` / `run-afa2dc48-5a39-4296-8131-8718ce5bb1e3`。未重放正式任务。

## 事务、争用和恢复

- `phase-review.log` 中 5 组状态机测试各 30 次。每轮重复上报 100 次开始证据只入账一次，同时检查失租、取消与完成竞争。AGY 进程夹具到 Console 投影 P95 为 3.674 ms。真实 AGY 独立无凭据环境仅验证了拒绝和缺失终态不会伪造成功，见 `agycheck/preauth.log`。已认证 AGY 正向执行仍待独立验证。
- `receipts-100-final.log` 中丢响应、封住迟到写、心跳否定回执各 100 次。十种写操作每轮包括 13 笔已提交后丢响应的写，仍只有一次 Run 和一次输出。`receipt-race.log` 注入 1、3、5、10 秒领取延迟，每次一笔领取、一笔确认，保持同一代次。操作回执只能确认控制中枢事务，外部副作用仍需单独取证。
- `evidence-db/summary.json` 的 3 轮隔离争用对照中，350 ms 快照释放前完成数由 0/20 变为 20/20。400 次读写总耗时由 685–889 ms 降到 147–167 ms。旧实现存在争用放大路径。原事故没有逐请求分段计时，无法从这组实验断言唯一诱因。
- `soak-final-30m.log` 记录八个隔离 Worker 共用控制中枢与 SQLite，30 分钟内全程保持第一代，租期 30 秒。7,200 次心跳 P99 为 27.91 ms，14,400 次其他非领取请求 P99 为 2.86 ms。2,880 次长轮询单列，P99 为 10.005 秒。账本仅写入 8 条初始心跳。开启长测时的源码见 `soak-final-source.txt`。其后调整了 AGY 证据和完成回执，关停另做竞态测试。空闲续租指标不能代表真实模型吞吐。

## 门禁及失败记录

- `gatesPostfix/results.tsv` 为产品提交 `4d850ab` 的双环境复验。在 `umask 0002` 和 `0077` 下，全仓 `go test -count=1 ./...`（44 个有测试的包）、`go vet ./...`、发布检查、Web 测试和构建、Guardian 11 项与远端客户端 9 项均退出 0。部署工具 42 项双环境记录在 `gatesFinal/results.tsv` 的 `deploy` 两行。随后产品修复未改部署工具、其测试或迁移实现。
- 首轮部署测试外层预算 380 秒不足。保留 `gates1/` 记录，核实并清理该批两个隔离子进程，重跑外层预算 1200 秒，断言与内部超时不变，分别约 395 秒和 418 秒通过。
- `gatesFinal/0002-go.log` 曾出现常驻 Worker 3 秒未退出。原超时在观测版 60 次复测中未重现，具体诱因未证实。另一个实测失败为关停撞上已提交的完成响应。用 `finish-wrapped-before.log` 和 `finish-before.log` 分别复现误报失败和不确定结果被吞。修复后关停竞态检测各 30 次、原连续任务 60 次、两个 Worker 包竞态检测通过，见 `finish-after.log`、`finish-process.log`、`review-worker-race.log`。
- 回执初测暴露空领取与提交回执区分、核对时序、否定回执被原始错误遮蔽，保留 `operation-first.log`、`op2.log`、`seal-negative-first.log`。网络验证曾遇就绪原因断言与隔离探针清理问题。迁移夹具初次错误假设已有主线程或只存在一条任务绑定。已按真实前提改用新夹具复验，未把首次失败计入通过。

## 正式环境与待办

- 正式库保持 v7。安装件、控制中枢与八个在线 Worker 均为 `6e0775a35f02a01e2438a8cfc19ddc2487f91199d15a1d4d876d47eca2af28c2`。本轮对三处错代的网络绑定经正式 `agent resume --no-open` 恢复，三个进程、InvocationID 和代次保持不变。在线八域均通过就绪检查，Quote 离线。见 `live-final.json`、`readiness-final.txt` 和各域 `*-resume.json`。
- 原取消任务仍为 `canceled`，原缺结果任务仍为 `uncertain`。未补写执行证据、未归因到无法证实的个人。待交接草案仍为 `local_prepared`，没有登记。本人确认和正式升级分别办理。
- 如获准切换，按[停机迁移流程](../../../operations/deploy.md#从-schema-v7-升级到-v8)执行。核验所有进程版本、原在线名单和线程后，再单独选择自动重核白名单。尚未做正式迁移、真实外部 AI 客户端复验或线上故障注入。
