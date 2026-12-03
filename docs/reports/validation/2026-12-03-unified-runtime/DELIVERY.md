# 单一版本发布与 Agent 就绪验收

正式 CLI 与 daemon 来自同一 `main` 产品提交 `b71803e12651497f63d3f2181c6cc8f9642cdc1a`。两次干净构建的 SHA-256 均为 `5c086066c89f4104357bd7b9b784625f0bcf493472e40f404f67df5d30b77452`。正式库为 schema v7，七个权威会话均解析到原 thread。[构建来源](evidence/corrected/release.json) · [正式进程与会话](evidence/corrected/daemon-patched.json)

## 执行策略修正与复验

- Codex 开始执行时，按冻结的网络设置核对本机已安装策略。正常冻结策略省略本机跨代网络证明；明确传入的非空证明仍须匹配。模式、策略版本、绑定版本和实际网络字段逐项保持原检查。[根因及负向验证](../2026-12-03-network-execution-evidence/DELIVERY.md)
- 最终工件在隔离真实 daemon 上建立 G1 网络基准。普通重启至 G2 后，单次派单取得正确模型答复，Task、Run 和对应 Journal 可核对。使用同一工件的官方 Codex 与 tmux 验证了退出后仍可在原 pane 的交互 zsh 执行命令。相关八个 Go 包、全仓 `go vet` 与发布门禁通过。[真实重启问答](../2026-12-03-inherit-query/DELIVERY.md) · [shell 回执](evidence/corrected/exit-shell.json) · [Go 测试](evidence/corrected/targeted.log) · [发布门禁](evidence/corrected/gate.log)
- 第二次切换在 v7 上进行。五域确认空闲并排空后，备份通过完整性和外键检查。新 daemon 读回原 Task、Run 和 Mailbox 身份与状态，正式 Web 根路径返回 200，匿名观察 API 返回 401。[v7 备份](evidence/corrected/v7-backup.json) · [正式切换](evidence/corrected/daemon-patched.json)
- 正式总指挥 G40 普通重启至 G41，控制面自动核验网络并写入 Journal 3089115。总指挥 G41、Identity G26、Voice G26、Rhythm G24、Pay G28 的运行二进制与正式 daemon 一致，CLI 与 attach 均显示“可开始工作”。四个可见专家保留各自原 thread/pane。窗口 1 选中时可见 `1:identity-service`，六个普通窗口的格式保持原值。全用户 systemd 失败单元为零。[五域就绪](evidence/corrected/five-ready.txt) · [各服务实际工件](evidence/corrected/pre-self-snapshot.json) · [tmux 核验](evidence/corrected/pane-formats.json)
- 修正版正式直询 Pay 的请求为 `73686d32-0967-4e0b-b579-05114ef90819`，返回值和源码相符。总指挥在原 thread 通过两个独立请求取得 Pay、Rhythm 的源码事实。Task `task-67f232bd-93a4-401d-a8ec-800dd35c75d7` 和唯一 Run `run-19c26956-18c2-4632-aa5d-9591c5e28d3a` 均成功，原生答复与正式 Run 正文一致。[正式问答回执](evidence/five/final-candidate/release-queries.json)

## 首轮 v6 → v7 上线

2026-12-03 20:29（北京时间）首次切换时使用 `4bbaf8b`，SHA-256 为 `3670bc0eb34213363fa71f788d062000d1a4ab873150e0199073b76dccdc568c`。以下记录保留从该工件查出真实派单失败的经过。[构建及 Git 元数据](evidence/release.json) · [首个工件读回](evidence/build-info.txt)

### 数据和服务

- 在正式库一致性副本上由产品迁移 v6 → v7。161 个 Task、161 个 Run、228 条 Mailbox 记录的身份和状态投影一致，数据库完整性及外键检查通过。通过真实 v7 daemon 的会话接口核实所有七个登记身份解析到原 thread。正式机六域经控制通道排空后，停止旧 daemon，再独立备份数据库和旧工件。随后原子安装，从实际 daemon PID 读回上述 SHA，正式库为 v7，原 thread 和账本再次核对通过。Web 根路径 200，匿名观察 API 401。[演练账本](migration.json) · [原会话对照](original-threads.json) · [停机备份](evidence/offline-backup.json) · [正式切换](evidence/daemon-switched.json)
- 恢复五域后，Identity G25、Voice G25、Rhythm G23、Pay G27 和总指挥 G39 同时通过 CLI 与 attach 的“可开始工作”检查。四个可见专家均恢复到准确的原 pane，总指挥沿用原 thread。Quote 保持离线。母体后台 G23 经正式 pause 排空，原 `@8/%83`、两个兄弟 pane 及正在执行的前台 turn 在此阶段保留。专属 Worker 与原生前台最后由独立 `oaxops` 接管。[实际进程](evidence/before-self.json) · [就绪门禁](evidence/ready-before-self.txt) · [母体排空](evidence/operator-background-drain.json)
- Pay 使用已核对的回环代理与 `CODEX_HOME`，私有环境文件权限 0600，旧回滚 drop-in 已删除。宿主 `oaxops` 安装件与源码一致，独立维护会话已验证最小 systemd 环境下可调用 Codex。两条指定的旧 ask 单元以及用户追加授权的五条旧失败标记均已清除。[安装核对](evidence/pay-ops-configuration.json) · [维护回执](../2026-12-03-oaxops-proxy/DELIVERY.md) · [清理前后](failed-reset.json)

### 行为验收

- 原生终端使用官方 `codex resume --remote`。真实 CLI 拒绝旧开关，正式 Fleet 数据的七条启动说明均展示直连。隔离真实 Codex 与 tmux 在 `/quit` 后返回同 pane 的交互 zsh，工作目录、输入回执和终端锁均已核验。现场 Identity 与 Rhythm 的选中标签完整，原六个非受管窗口的两种格式逐字节相同。[Fleet 输出核验](evidence/fleet-description.json) · [首个工件的 shell 验收](evidence/exit-shell-installed-candidate.json) · [窗口核对](evidence/pane-formats.json)
- 正式网络发布为本机首次运行的新工件建立基准。隔离真实 Worker 相同配置连续重启两代通过就绪检查，变更 `NO_PROXY` 后拒绝旧基准并产生失败审计。正式总指挥普通 systemd 重启至 G39，控制面自动应用新绑定并写入事件 3088413。[首个工件隔离验证](evidence/network-restart-installed-candidate.json) · [网络不变量](../2026-12-03-network-restart/DELIVERY.md)
- 正式 v7 的 `openagentx ask pay-service` 返回有效源码答复，请求 `5e50d3ca-a28b-4c6c-9661-1ea8eb35ccb8`。总指挥首条派单在进入模型前由执行策略检查拒绝，Task `task-519689a7-c1da-4e6c-bcca-4c44788ebde8` 唯一 Run 保持 `uncertain`。冻结策略与本机策略的唯一差异是用于 Worker 跨代核验的 `inherit_evidence`。Journal、官方 app-server 和只读恢复预览均已核对，原 thread 空闲，无待恢复 turn。[问答及首个失败记录](evidence/five/initial-3670bc0/release-queries.json)
- 46 个 Go 包、全仓 `go vet` 和发布门禁通过。首次候选通过英文符号门禁，但读回真实 Fleet 仍见旧中文说明。已修正状态生成处，并把该文案纳入发布门禁。既有 Console 的 AGY 审核详情刷新用例单独复验仍失败，保留其调查记录。冻结的九份 ADR 与发布前一致。[包测试](evidence/go-test-packages.log) · [发布门禁](evidence/release-gate.log) · [既有 Console 失败](../2026-12-03-network-restart/evidence/console-targeted-retry.log) · [ADR 校验](evidence/frozen-adrs.json)

## 母体原会话交接

上述五域验收期间，母体旧 Worker G23 已排空；操作者继续在原 `@8/%83` 完成当前 turn。独立宿主维护程序以该 turn 正常结束、原 thread 空闲和队列为空作为接管条件。Quote 继续保持原有离线状态。[交接前进程实况](evidence/corrected/pre-self-snapshot.json)

- 独立维护已于 2026-12-03T21:09:37+08:00 完成原 `@8/%83` 接管，母体 G24；六个在线域均“可开始工作”、Quote 保持离线且 failed 为空；[实际交付与双回执](../2026-12-03-oaxops-self-cutover/DELIVERY.md)。前文交接前现场保留。
