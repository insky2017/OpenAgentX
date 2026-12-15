# 2026-12-15 部署中断恢复与 AGY 核验

## 现场与原因

- 北京时间 14:28:30，部署 `20261215T062418545145Z-afe3cbd82545` 已切到 schema v8。收据仅列 `career-strategy` 的 Runtime 为 active，没有活动 Task 或 Run。旧工具在每次启动和网络核验前重新要求全局空闲，因而只有 3 个 Worker 启动、2 个就绪。保留原 failed 收据。
- 旧检查将 AGY 服务组内任意子进程当成活动工作。34 秒采样中观测到 3 次周期性版本检查，期间该域无业务执行且可接单。隔离演练复现了误判条件。收据缺当秒的子进程信息，无法确定当时是哪一个进程。
- 在该 Worker 的环境和工作区核验 `agy-graft` 1.5.31，`login --status` 明确已登录，`usage --json` 返回有效用量，原会话在本地列表中唯一匹配。凌晨一次查询缺少 AGY 最终结果，01:25:57 标记 uncertain，约 0.4 秒后出现 Mailbox 请求超时。因果未证实，未重发。12:51 的另一笔查询耗时约 190 秒，已交付结果。

## 处置与实测

1. 按原名单补起 5 个未启动的 Worker，逐域经正式入口核验网络。15:08 复核 CLI 与 attach，8 个在线域均就绪。career-strategy G3、identity-service G37、luqiyuan G2、oneaxe-voice G38、orchestrator G53、pay-service G40、rhythm G36 可立即接单。openagentx G36 当前原生会话活跃，可排队。quote-service G55 保持离线。严格全空闲检查退出 1，部署只读检查退出 0 且 `safe_to_apply=false`，仅当前会话阻止停机。
2. 本机 CLI、中枢及 8 个在线 Worker 的 SHA-256 为 `acb3ca70219264847289acc02fc67d7d9bf15bb18f05e1479da81820ce77f4aa`。HTTP 首页与 app.js 匹配已安装文件。
3. 修复提交 `c71325d5a4fec4873615dddeb23cae40cb1994e2`。停机前仍全局排空，恢复时逐域启动和核验。短时子进程有界复查，持续未知则拒绝该域，其他域继续。仅原子更新部署工具，安装件与提交件 SHA-256 均为 `3d9d0df2df929f42ec052c00bdb04b1813fe912025e19dadf7450c5ab215ea22`。更新前后中枢、Worker PID 和原会话不变。没有重跑正式迁移。

## 验收边界

- 首轮定向 5 项中 4 项仍断言单域失败后全局停止或全局只写一次。改为逐域断言不重发、健康域继续、离线域不启动，定向 7 项通过。最终部署工具 50 项、AGY 适配器 25 项及发布检查通过。
- 隔离 v7 到 v8 演练在版本探针重叠时通过。真实 CLI、中枢及 Worker 连续完成两次查询，第二次沿用第一次的 AGY 会话。模型端使用确定性夹具，未向正式业务派单。
- 恢复期间另有 4 个域首次心跳返回 `409 STALE_VERSION`。隔离库仅改变运行时文件指纹即可复现旧网络证明失效。现场新代次已重新核验，Go 首次心跳处理尚未改动。后续应保留代次隔离，让受影响域维持心跳并等待重新核验。

私有证据位于 `~/.local/state/openagentx/validation/2026-12-15-owner-handoff/deployment-01/recovery-01/`。该目录 18 项证据的清单 SHA-256 为 `7eaa475ede3a52b54c2e4e9064117fe06a5730769bc562239909f7ccbcc13b78`。
