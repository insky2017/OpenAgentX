# 同一受管 Agent 正常重启后的 inherit 网络重新核验

## 本批结果与范围

- 在现行 **schema v7** 上实现：同一受管 Codex Agent 正常释放上一代 Worker 后，新一代重新核验实际网络输入、真实传输和 Runtime health，成功后自动对齐绑定，无需再次手动 `agent resume`。
- 隔离 E2E 工件验证了 generation **1 → 2 → 3**；第 2、3 代正式 `agent status ID --json` 均为 `readiness.ready=true`、`can_start_now=true`、`reason=可开始工作`，`/api/console/v1/attach` 的 `readiness` 同样为真。
- 改变真实 `NO_PROXY` / `no_proxy` 后，第 4 代网络重验失败，CLI 和 attach 都不可就绪；旧 applied generation 保留，新的失败审计持久化。没有业务模型调用，正式 Task 表总数为 **0**。
- 未变更冻结 ADR、schema、正式服务或 tmux。此分支是源码与隔离验证交付；不代表已安装、线上滚动通过或完整 ADR-007 已接受/实施。

## 实现与安全边界

已有网络工作流的正式 test / publish / apply 为首代建立 `NetworkPolicy.inherit_evidence`，仅存于现有 `runtime_backend_registrations.network_json`，不增加 SQL 字段或迁移。已有旧工件没有可比较证明，必须在新 daemon / Worker 上通过正式网络应用建立一次基准；不能凭空接受旧 generation。

启动及绑定拉取只向满足条件的新 Worker 提供前一代 `inherit_policy`。必须是同一 Agent、同一已认证 principal、紧邻下一 generation，前一代明确 `worker.released` 且 offline，绑定仍为 applied 且版本和应用快照一致。崩溃/租约过期接管、跨主机/boot/网络 namespace、缺少基准、命名代理、direct、外部 Codex app-server endpoint 均不进入自动对齐。

自动重验还要求新 Worker 的实际本地网络策略仍为 inherit/default，禁止把已改为 direct 的配置假设为 inherit 后覆盖。正式 owner apply 先实际应用目标策略，再核验该 Runtime 的真实 health。

Worker 以受控 materializer 私有 key 计算 HMAC，输入包括 UID、machine-id、boot-id、netns、路由和接口地址、DNS/hosts、实际过滤后的代理/服务端地址/信任环境、系统及配置的信任证书、Codex 网络相关配置、稳定账号标识及精确 Runtime/policy。IPv4/IPv6 引用和使用计数已排除。OAuth 的 access/id/refresh token、刷新时间、mtime 不参与证明；UI/model 选择标量和 tui/notice/history 段不参与证明。未知配置保守保留；含多行 TOML 字符串的配置保留全文，不用不完整解析去忽略其中可能的网络设置，因此这种少见配置的纯 UI 编辑也可能需要显式重新应用。

每次重验通过宿主已有 `curl -q` 执行无认证 HEAD，并调用实际 Codex Adapter health；前后快照还必须一致。默认 HEAD 目标为 `https://chatgpt.com/`；配置 `OPENAI_BASE_URL` 时使用其 origin 根路径，清除 query/path/fragment，拒绝 URL userinfo，明文 HTTP 仅允许 loopback。无认证 401/403 可证明传输响应，**不证明账号认证、模型调用或业务请求成功**。curl 接收实际 Worker 环境，stderr/stdout 不进入日志；凭据不进入 argv。缺少 curl、证书/路由等必需输入不可读、探测失败或 Runtime 身份变化均 fail closed，不自动重试失败绑定。

此证明覆盖本机受控网络输入相同及当时实际连通，不证明上游代理内部规则或整个互联网路由没有改变，也不抵抗已掌握 Worker 凭据并可替换 Worker 代码的攻击者。它不扩张原有 Worker 信任边界。

Heartbeat 确认继续先验证 token/principal/instance/generation/fencing/lease，再在单事务内重读前代来源、绑定、Runtime、Backend health，执行带原应用 worker/generation/version/policy 条件的 CAS，同时写当前注册网络快照及审计。失败更新 desired_status=failed，不伪造 applied 字段；并发 owner rebind 胜出，延迟确认不覆盖它。原调度就绪校验未删除或放宽。

## 验收证据

| 验收项 | 结论与证据 |
|---|---|
| 最终工件、schema v7、真实 Codex/curl 版本与源文件摘要 | [provenance](evidence/provenance.json)、[source-files](evidence/source-files.json) |
| 正式首代注册、网络 test/publish/apply 与一次正式激活 | [激活回执](evidence/final/04-activate.json)、[正式 HTTP 记录](evidence/final/http/) |
| 第 2 代自动重验，无 resume/re-publish | [CLI status](evidence/final/status-after-2.json)、[attach](evidence/final/ready-generation-2.json) |
| 第 3 代自动重验，无 resume/re-publish | [CLI status](evidence/final/status-after-3.json)、[attach](evidence/final/ready-generation-3.json) |
| 第 4 代环境变化拒绝 | [CLI status](evidence/final/changed-status.json)、[attach](evidence/final/changed-environment-attach.json) |
| source/target generation 审计与零模型 Task | [最终结果](evidence/final/result.json) |
| 旧实例/错误 fencing 拒绝、证明变化拒绝、事务回滚、幂等、owner rebind 竞态、调度阻断 | [真实 SQLite/工作流集成测试](evidence/targeted-final.log) |
| 实际 HTTP HEAD、Runtime/endpoint 失败、密钥变化、OAuth 刷新/UI 编辑稳定、provider 网络配置变化 | [网络证据集成测试](evidence/targeted-final.log) |
| 本地策略改为 direct 不得被旧 inherit 覆盖；显式 apply 核验真实目标环境（真实 Codex app-server + loopback HTTP，零模型 turn） | [提交前安全补验](evidence/local-mode-real.log) |
| 隔离进程清理，证据保留 | [cleanup](evidence/final/cleanup.json) |

提交前边界复核补上了本地 mode 变化拒绝及显式 apply 后再 health 的顺序。既有 E2E 的 inherit → inherit 正向流程与结果不受影响；新增 direct → inherit / changed-local-mode 分支由上述真实 Adapter 补验覆盖。按主协调代理要求不重复整套矩阵，整合后的唯一候选由主协调代理构建并做正式验证。`provenance.json` 区分 E2E 二进制与本分支提交候选二进制，不将两者混称。

`go test ./...` 除一项 Console UI 测试外其余包通过；`go vet ./...` 通过。Console 的 `TestIsolatedDefaultProfileWorkflowShowsTaskProgressAndKeepsWorkerResident` 在 `workflow_integration_test.go:412` 的 review detail refresh 失败，定向复验同样失败，已停止该路径。该 AGY fixture 不走新 Codex 重验逻辑，主协调代理裁定本批保留未过记录，不扩散修复或重复验收；**不宣称全仓测试通过**。[全仓首次记录](evidence/go-test-all-first.log)、[定向复验](evidence/console-targeted-retry.log)、[vet](evidence/go-vet.log)。

首次失败与中间验收未被覆盖：

1. [首次脚本字段错误](evidence/first-harness-field/failure.json)：误读顶层 ready；实际字段为 readiness.ready。
2. [缺少真实代理输入](evidence/missing-proxy/failure.json)：隔离脚本清空 proxy 环境，正式 apply 探测失败且保持不就绪；随后显式继承真实代理作为测试输入。
3. [仅 attach 的中间通过](evidence/attach-only-provisional/result.json)：CLI 仍是 local_prepared，因此只能证明 attach，不作为最终 CLI 验收。
4. [激活遗漏被硬断言捕获](evidence/prepared-status-harness/failure.json)：离线 prepare 后只 apply 身份不等于正式激活。最终脚本首代增加正式 `agent resume --no-open`，其后两次重启均不再调用 resume。

脱敏副本与 [SHA-256 manifest](evidence/manifest.json) 入库；私有原始环境、owner 密码、Cookie/CSRF、完整 fencing token 不入库。[凭据比对扫描](evidence/secret-scan.json)。

## 复现与发布门禁

复现脚本为 [inherit_network_restart_e2e.py](../../../../scripts/validation/inherit_network_restart_e2e.py)。它创建唯一 profile/Agent/Socket，启动自身 daemon/Worker，使用真实 Codex app-server 与继承的真实 proxy 环境；PATH 中的 tmux/systemctl 拒绝入口避免接触正式宿主控制。它不启动模型 turn，也不修改正式服务。

```sh
go build -o /tmp/openagentx-network-ready ./cmd/openagentx
python3 scripts/validation/inherit_network_restart_e2e.py \
  --binary /tmp/openagentx-network-ready --web web \
  --profile /absolute/private/new-profile \
  --evidence /absolute/private/new-profile/evidence
```

发布必须先使用识别新 JSON 字段的新 daemon，再逐域激活新 Worker。旧 Worker 没有证据时仍须显式建立首代基准；daemon 升级本身不等于 Worker 已升级，也不代表跨 daemon 中断自动容错。需按既有正式生命周期正常释放 Worker，保持 thread、模型及业务状态，再执行本批网络核验。

每个原先在线域的最终发布硬门禁必须同时核对：

- `agent status ID --json` 是在线状态对象，`readiness.ready=true`；空闲验收再要求 `can_start_now=true`。
- 正式 `GET /api/console/v1/attach?agent_id=ID` 的 `readiness.ready=true`（不是顶层 ready），目标 Backend healthy，worker_status=online，instance/generation 与当批预期一致。
- 原业务 thread、实际进程二进制 SHA 与本批交付匹配。不能以监听端口、online 或 heartbeat 代替 ready。

整合分支的实际统一门禁为 `scripts/validation/verify_agent_readiness.py`（由主协调代理另批提交到 main）。发布入口必须调用该门禁；本分支未修改任何旧归档发布脚本或证据。
