# 2026-12-15 · AGY ACP 隔离验收

- 产品提交 `f7581cc3f3f2071c5a3e21889290e7c596f82596`，树 `4b6bb9e88e60ed1194bd9fed4b3a1d1f6348cac5`。新增可选 `agy-acp`，保留 `agy-batch`。未部署、未重启正式服务、未派发业务任务。切换说明见 [AGY 日常使用](../../../operations/agy-daily-workflow.md)。
- 本地证据目录为 `~/.local/state/openagentx/validation/2026-12-15-agy-acp/`。在该目录执行 `sha256sum -c evidence.sha256` 可校验 40 项。清单 SHA-256 为 `64ab9f0a53c8eff84db0205566dd1c5c0a7345de4e6defbbc1cd56faa5d685e6`。仅提交本文与其校验单。

## 真实行为和隔离边界

| 核验 | 结果 | 本地记录 |
| --- | --- | --- |
| AGY 1.5.31，协议 v1 | `agy-graft acp --stdio --include-default-customizations=false` 走 JSON-RPC。加载历史可能重置模型，提交前用 `session/set_config_option` 核对 Hydrogen 和 low。真实取消收到 `stopReason=cancelled` | `probes/hydrogen-*.log`、`probes/native-resume.log` |
| 隔离 CLI → 控制中枢 → Worker → AGY | 首轮仅从临时文件读取随机内容，下一轮不调用工具仍准确复述，文件内容未变。两轮都有真实运行事件及 `query_result_delivered` | `r03/report.json` |
| 批处理切到 ACP | G1 由批处理接单。停止这个隔离 Worker，启动 G2 并重新核验网络。第二次 `ask` 复用同一会话并准确回答。分别覆盖显式模型和新 Worker 未配置模型列表，后者只登记了 `gemini-4-hydrogen-low`。Worker 仍在线，空闲后无子进程 | `r04/report.json`、`r05/report.json` |
| 审批与取消 | 隔离控制中枢与 Worker 实际收发，协议夹具触发批准一次、拒绝一次、运行中取消、审批中取消。控制请求 HTTP 200，Mailbox 已接收，两次取消均记录 `control_cancel`。未用真实厂商工具触发审批 | `approve-01`、`reject-01`、`hold-01`、`cancel-approval-01` 下的 `report.json` |

最终工件的迁移验证为 `r05`。首轮 `task-38ac721e-f141-40d7-89c2-08eea3578229` / `run-c79f97d6-bc39-4d06-906b-6aea213c6087`，续问 `task-ea8465d9-2ab8-4508-ae0f-5583762079b2` / `run-26f6f183-9756-433c-acd2-6a0b3056add1`。两轮会话摘要均为 `b6ac24decd3c4474`。所有实际模型请求只用 `gemini-4-hydrogen-low`。

## 工件与检查

- Go 1.22.4，指定本工作树的 `GIT_DIR` 和 `GIT_WORK_TREE` 后执行 `go build -buildvcs=true -trimpath`。重建逐字节一致，`vcs.modified=false`。本地 `candidate/openagentx` SHA-256 为 `c0dcb3b77182254eb8e14a1ca19763dfa36c27829a01423954d4df1d617a7d54`，`candidate/oax-deploy` 为 `ac5bd3ca52e20b32331a7688c0ad09c5c799975c24840d306b7c70e7760048d5`。
- `r03`、`r04` 和审批/取消夹具使用 `previous/openagentx-02`，SHA-256 为 `5b9391d01adb2e61326041152c5eee8ca21e1204925bf415ffee9c6cbcbdae4f`。默认构建误取外层 Git 元数据，已用产品提交按原方式复建比对，再用上面的显式 Git 环境构建最终工件。两者分别留证，见 `verified-build.json`。
- `go test -count=1 ./...` 通过 44 个有测试的包。`go test -race -count=1 ./internal/runtime/agy`、`go vet ./...`、`./scripts/check-legacy-control-paths.sh --release` 通过。`python3 -B -m unittest tests/operations/test_oax_deploy.py` 通过 51 项，包含拒绝错配协议与忙碌 Worker 不暂停其他域。冻结 ADR 9 份哈希不变。
- 重点覆盖 `TestACPBoundResumeAndReplayIsolation`、`TestACPFailClosedWithoutPromptReplay`、`TestACPNativeDecisionAndCancel`、`TestPhaseAGYACPRequiresMatchingSessionAndLiveUpdate`。错误会话、旧回放、模型不匹配、绑定失败、断流和无终态均不能导致重复投递或误报成功。

## 首次失败与未验证项

- 隐藏路径下的测试工作区被拒绝，改用独立私有临时工作区。隔离 `XDG_RUNTIME_DIR` 后登录不可见，保留用户桌面运行环境并使用独立 HOME 后真实链路通过。未降低工作区和登录检查。
- 只读核对发现用户指定的历史会话与控制中枢现有绑定及工作区不同。断网临时副本可由官方 CLI 识别，原文件哈希未变。无登录的 ACP 返回 `-32000`，受限网络中也未通过登录检查。未对指定历史发起模型请求，未证明它可完整恢复，也未改绑。只切适配器会保留控制中枢选定的会话。正式交接前须核对会话与工作区。
