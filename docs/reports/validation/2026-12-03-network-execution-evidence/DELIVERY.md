# inherit 重启证明与冻结执行策略的比较修复

- 起点为正式 main `4bbaf8b`；本批只修改 Codex `StartTurn` 的执行策略等价比较，不修改 schema、冻结 ADR 或正式状态。
- 真实上线 G39 暴露的触发条件：Worker 重启重验后，Adapter 安装策略含本机 `inherit_evidence`；daemon 从权威绑定生成的冻结执行策略不含该字段。两者实际网络、授权与版本相同，但旧 `reflect.DeepEqual` 在启动模型前拒绝。
- 现在仅当两边模式都是 `inherit` 且冻结策略没有 `InheritEvidence` 时，在比较用的 installed 值副本中清除该本机字段，再完整比较。显式相同 proof 继续按原样执行；显式不同的非空 proof 仍在模型前拒绝。安装快照中的签名、冻结对象和跨代证明校验均保留；没有放宽模式、policy version、binding revision、manifest、Runtime identity 或其他实际设置。

## 影响路径核对

| 路径 | 结论 |
|---|---|
| `codex.Adapter.StartTurn` | 唯一把冻结策略与安装策略完整比较的执行拦截；本批修复此处。 |
| `codex.Adapter.ApplyNetworkPolicy` | 完整相等判断属于安装快照更新语义，必须保留。忽略签名会错误跳过本机证明更新，本批不修改。 |
| `codex.sameNetworkEnvironment` | 比较实际生成的子进程环境；用于判断是否需重启 Runtime，本来就不把本机证明当环境字段。不是执行授权比较，本批不修改。 |
| `sqlite.sameNetworkPolicy` | 按全部实际执行/授权字段比较，未比较本机证明；本批不修改。 |
| `BackendPool.RevalidateInheritBinding` | 严格匹配宿主证明和绑定版本，再安装策略；本批不修改。 |
| `BackendPool.PrepareRunNetwork` | 不注入或删改冻结 inherit 策略；本批不修改。 |

## 验证

1. [修复前回归](evidence/before.log) 在第二个 Adapter 安装真实 HMAC 签名后，准确复现 `Codex execution network policy differs from installed host policy`。
2. [修复后协议集成](evidence/after.log) 使用真实 loopback HTTP、实际 materializer HMAC 和两个 Adapter 实例。两次宿主重验签名相同；第二实例持有签名，冻结请求无签名，完整经过 `thread/queue/add`、`thread/queue/start`、终态与关联 reply，得到期望结果，安装签名与冻结请求均未被比较逻辑修改；显式带相同 proof 的下一请求也完整执行成功。
3. 同份回归证明 显式不同非空 proof、mode、policy version、binding revision、manifest 等不匹配仍在任何 provider RPC 前失败；不合法的 direct destinations / materialization 仍先被原有输入验证拒绝。修复前日志后两项失败是测试最初过度限定错误文本；修复后断言正确要求“拒绝且没有 provider RPC”，没有修改产品输入验证。
4. [整个 Codex 包](evidence/codex-package.log) 通过；[权威状态相关集成](evidence/authoritative-boundaries.log) 的 fencing/CAS/rollback、mode workflow、当前 generation 后端可派单门禁通过。该命令里的 opt-in 真实 Worker 用例明确 SKIP，不冒充已运行。
5. 编译通过，冻结 ADR diff 为空，见 [来源与构建](evidence/provenance.json)。未重跑现有完整矩阵。

本批新增协议测试使用确定性 provider fixture，不将其标为真实模型 E2E。独立验证代理负责基于整合后的唯一候选，执行正式隔离 daemon 首代网络应用 → 普通重启到下一代 → 单次受控模型 query，并核对 Task、Run、Journal 和答复。现有真实网络变化拒绝证据可复用：[实际代理环境变化](../2026-12-03-network-restart/evidence/final/changed-environment-attach.json)、[实际本地模式变化拒绝](../2026-12-03-network-restart/evidence/local-mode-real.log)。正式集成和上线由主协调代理负责。
