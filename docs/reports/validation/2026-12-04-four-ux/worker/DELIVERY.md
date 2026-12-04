# 已登记 Worker 的短断恢复

- 基线为 `5b42ab9e60a21f5649165ad4c7ba417829c25b17`。隔离 UDS 上已登记的 Worker 在连接建立前遇到 `ENOENT`，原先会从 claim 循环把错误交给 errgroup，取消心跳和其他循环。首次用例在 0.14 秒内复现退出。
- 控制面返回有效注册及初次心跳后，Worker 对可恢复的传输错误暂停接单。新的心跳以原实例、generation、fencing 和会话凭据通过正式 API 的事务校验并收到 HTTP 204 后，Worker 才恢复轮询。授权拒绝、租约过期和不确定写入会退出。已登记的 Worker 在该进程内不重新注册。
- 可恢复错误包括轮询 POST 在 dial 阶段的临时连接失败，以及读取网络绑定时的 EOF、reset 或超时。普通心跳也会写 Event Journal。对心跳、mailbox/control/network claim、BeginAttempt、事件、Finish、ACK 和 release 等写入，已发送后的 EOF、reset 或超时保留不确定结果，进程不重放。注册、Run、ACK 和 release 路径未增设自动重试。Worker 客户端拒绝重定向及无效的成功回执。
- 服务端默认 Worker 租期 30 秒，UDS 客户端总超时 40 秒。注册回执给出 `LeaseUntil` 和 `LastHeartbeatAt`，续租仅返回 204。Worker 取两项服务端时间之差作为本会话的保守租期，从本地请求开始的单调时钟计时。普通心跳间隔至多租期的三分之一，单次心跳最多 5 秒、租期的四分之一和剩余租期三者之最小值。退避从至多 100 毫秒起，封顶 2 秒并受剩余租期约束。long-poll 的服务端等待取剩余租期的一半并向下取整，HTTP deadline 另留最多 2 秒回包时间，始终受已确认的租约截止限制。零容量时服务端最多等 1 秒，以便重新报告可用容量。
- 容量或后端状态变化只影响后续准入。收到回复前保持在途 claim；已收到的 work 若遇断连则等正式复核。Worker 跟踪暂停代次，早于断连发出的心跳即使随后成功，也不能凭旧回执放行。应用绑定、后端探测和网络工作分别运行，避免阻塞周期心跳。

## 实际验收

使用 Go 1.22.4、临时目录内的 SQLite、私有 UDS 及 loopback TCP。登记、续租、领取和 ACK 经过真实 Worker HTTP handler、WorkerService 和仓储事务，故障仅注入在夹具传输层。Runtime 使用可控适配器。原始记录在 `~/.local/state/openagentx/validation/2026-12-04-four-ux/worker/`，本报告随附的 `summary.json` 列出各文件的摘要。

| 场景 | 观察 |
| --- | --- |
| UDS 路径暂时移走后恢复 | 全程登记 1 次，恢复核验前新 claim 为 0。随后完成 1 条 health_check 的事务 ACK，并进入下一次控制轮询。 |
| 租约耗尽 | 700 毫秒夹具在最终运行中约 707 毫秒后返回 lease expired，登记 1 次。 |
| 旧代次、旧 fencing、无凭据 | 分别在恢复心跳请求上注入不匹配值，真实服务拒绝。三项后续 claim 均为 0。 |
| 已提交的 control claim 丢回包 | EOF、TCP RST 和客户端 deadline 三次独立实验，每次收到 1 次请求、提交 1 条 claim 事件、0 次 ACK，Runner 返回不确定写错误。 |
| 已提交的 mailbox claim、容量变化、读取绑定 EOF | 保留原 claim 至恢复核验，线上请求与数据库提交均为 1。复核前 BeginAttempt 为 0，复核后原回执触发 1 次 BeginAttempt。该夹具的后端缺少执行授权，客户端收到明确的拒绝。 |
| 30 秒预算及晚到回执 | 使用与本地相差多年的服务端时钟和已过去的本地发送时刻，验证预算锚点、轮询回包余量，以及断连前或租期后才返回的心跳不能重开准入。 |
| 既有流程 | Worker 与客户端两包全量 race 通过，包括 resident Run Manager、drain/force-stop、运行中控制、慢探测和独立 tmux socket 的状态观察；另通过四项控制面集成用例。 |

## 命令与边界

`/home/sky/tools/go/bin/go` 为下列命令所用的 Go。通过项退出码均为 0。

```text
go test -timeout=2m -race ./internal/worker ./internal/client/worker -count=1 -v
go test -timeout=1m ./internal/controlplane -run 'TestUnixHTTPWorkerAPIEndToEnd|TestHeartbeatSecurityErrorsPrecedeAckOwnershipAndRollbackUnknownBackend|TestHeartbeatSlidesTokenAndRenewsActiveRunLease|TestWorkerControlLongPollHonorsContextCancellation' -v -count=1
go vet ./internal/worker ./internal/client/worker
git diff --exit-code 5b42ab9e60a21f5649165ad4c7ba417829c25b17 -- docs/decisions
```

- 基线红灯为 `TestWorkerReconnectRestoresAdmissionAfterVerifiedHeartbeat`，退出码 1。中途一次全包 race 发现新增夹具在服务端写回 BeginAttempt 后抢先取消了客户端，正确触发 uncertain，退出码 1。夹具改为等待真实客户端收完拒绝回执后才停止。该用例连续三次复验、最终两包 race 均通过。
- 冻结 ADR 的基线 Git tree 为 `45a944a859ddbd403f81de93bcc5e95f8a5d8fcb`，9 份 ADR 逐文件 SHA-256 在原始证据中。现网服务、正式 tmux 和用户会话未参与。居留中的真实模型 Run、前台会话连续性、mTLS 传输断连和新 Worker 注册前的恢复未做验证。已有的真实 Codex inherit 模式用例因未设置专用环境变量而按原规则跳过。
- 恢复预算依据同一服务配置下的租期。所有写请求仍受控制面的实际租约检查；服务在会话存续期间改短租期且心跳 API 无新期限回执时，客户端无法从 204 得出新时长。若网络切断时有在途写，其结果无法核对，仍可能退出，由控制面按现有租约和 uncertain 语义收尾。
