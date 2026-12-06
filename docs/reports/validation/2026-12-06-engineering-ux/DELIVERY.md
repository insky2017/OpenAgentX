# 2026-12-06 工程收尾与高频体验交付

- 本批 **3 项工程收尾 + 5 项体验改进均完成，隔离验收 PASS**。源码基线 `2f5b87ea5cc76e0df100b9310d55a6d4bd7d29d9`；合流产品 `be63f6c4e43660fe4357dc2a88a311626becd777`，tree `f836055d5c207e3c7049293a89f352fc07320787`。后续提交仅补本报告与当前使用说明，产品和依赖未再变化。
- 四线分别在 `eu20261206/fixtures`、`web`、`accounts`、`native` 独立 worktree 提交；按夹具 → Web → 账号/CAS → Native 合流到 `eu20261206/integration`，另有一次 Web 交付范围措辞补正。完整提交、路径和检查结果见 [summary.json](summary.json)。集成源码由独立验证代理只读复核，无阻断意见。
- **未部署**：没有覆盖正式 CLI、Guardian、Web 或 skills，没有重启/停止正式服务，没有操作正式 OAX 窗口或向正式领域派测试任务。Git 合入不改变当前运行基线。

## 结果与实现位置

| 项目 | 本批结果 |
| --- | --- |
| E1 测试隔离 | oaxops 夹具显式目录 0700 / socket 0600，默认拒绝意外 `systemd-run`；仅指定真实回执测试使用独立单元并 collect。四处宽权限负向夹具显式 chmod，生产 `RequirePrivate` 未放宽。Console 原网络绑定故障本轮未复现，保留原断言，全仓双 umask 通过。 |
| E2 当前运行基线 | `AGENTS.md`、`RELEASE-HISTORY.md` 更新宿主来源和只读核验边界，区分运行件与本批候选。 |
| E3 历史证据 | 9 份冻结 ADR 和 6,717 个原有报告/证据文件零改动；新校验单仅列当批静态摘要及私有不可变快照，规则写入 `AGENTS.md`、`scripts/validation/README.md`。 |
| U1 问题正文 | `web/src/main.jsx` 精确剥离固定 InquiryInstructions，气泡、待办、历史和跨仓子任务摘要显示实际问题；标注“跨仓询问”，原文复制保留完整提示词。 |
| U2 频道顺序 | 总指挥 → 待办专家 → 在线专家 → 离线专家，同级稳定排序，不改所选频道/URL。 |
| U3 原生入口 | `internal/cli/fleet`、`internal/nativeterminal`、`internal/fleet`、`internal/cli/overview`：交互 TTY + 本机 owner/console.control + 本机 Codex 配置才默认原生；`--web` 显式选指挥台。缺窗先预检后仅建目标窗，已有原生窗验身份后切入，目标 pane 0 原地启动防递归；脚本、非 owner、非 Codex 及旧显式模式保持兼容。 |
| U4 模式与未读 | 按主体/频道保存问答或执行；总指挥无偏好时默认问答，reply 锁定不变。新终态在非当前频道显示蓝色未读点和标题数量，切入清除，断线回放不漏报、不重复计数。viewer/caller 权限未扩大。 |
| U5 账号与远端控制 | `openagentx user list [--db PATH] [--json]` 只读安全投影，不读取密码哈希；`clients/oaxctl` 新增 approve/reject/cancel，CSRF、显式任务版本、稳定幂等键及失败不自动重发均保留。 |

**审批链路必要修复**：真实 HTTPS 探针证实旧审批 API 忽略 `expected_version`（Task 版本 3、提交 103 仍落库）。`5e4bd8e` 在正式命令入口同一事务中执行任务 CAS，先识别同幂等回执再拒绝过期版本；保留权限、原生 Run 版本和审批时效检查。Web 同步使用 `task.version`，缺失时只读补查，冲突供人工重试。没有修改 schema 或放宽 RBAC。首次失败和复验分别保留在[账号线报告](accounts/DELIVERY.md)。

## 验收

以下命令在 **umask 0002、0077 下各运行一次，全部 exit 0，未跳过或以超时代替通过**：

| 命令 | 0002 | 0077 |
| --- | --- | --- |
| `go test -count=1 ./...` | 0 | 0 |
| `go vet ./...` | 0 | 0 |
| `./scripts/check-legacy-control-paths.sh --release` | 0 | 0 |
| `npm --prefix web test` | 0 | 0 |
| `npm --prefix web run build` | 0 | 0 |
| `python3 -m unittest tests/operations/test_oaxops.py` | 0，11 项 | 0，11 项 |
| `python3 -m unittest tests/client/oaxctl_http_test.py` | 0，9 项 | 0，9 项 |

- **同一最终候选原生验收 8 项通过**：真实 CLI → 隔离 daemon/Worker → 官方 Codex app-server/PTY/tmux，覆盖 TTY 缺 session 建单窗、总览缺窗不动分屏 PID、已有窗跳转、tmux 外 attach、同 profile 创建锁、非交互及 `--web` 兼容、预检失败无残窗。仅模型上游替换为确定性 loopback fixture。tmux 3.4、Codex 0.174.0；原始 PTY、Task/Run 与清理记录位于 `integrated-native01/`。
- **同一最终候选 HTTPS 109 项通过**：真实 daemon + TLS 代理 + oaxctl + user list；owner/operator 审批/取消落库及 Mailbox/Journal，caller/viewer 403 且无账本变化，CAS 冲突与幂等回放，列表无敏感输出且不建库/迁移。Worker 协议夹具领取并确认结果，未声称模型实际执行了工具授权。见 `integrated-https01/result.json`。
- **真实 Chromium 153 三尺寸 160 项 + 角色/审批 46 项通过**：390×844、412×915 触控与 1280×900，检查正文/原文、子任务摘要和气泡边界、排序与 URL、模式隔离、未读/重连、caller/viewer 控件、离线草稿及审批冲突。最终构建 app.js/css 与 Web 子线已验产物一致；脚本在集成树再次实跑。该矩阵使用确定性 API/SSE fixture；Web 子线另有真实 Go Auth/Panel + TLS + SQLite 的 9 项会话浏览器证据，层次分列，不冒充真实业务 Worker。
- 独立源码审查 `review01.json` 无阻断；`git diff --check`、相对文档链接、新批次各 `SHA256SUMS` 检查收口记录在私有 `documentation-checks.json`。隔离服务、专用 tmux 和浏览器已退出；`oaxops-runtime-*` 单元为 0。

首次失败与处理分别保留：[夹具](fixtures/DELIVERY.md)、[Native](native/DELIVERY.md)、[账号](accounts/DELIVERY.md)、[Web](../../../../web/validation/2026-12-06-engineering-ux/DELIVERY.md)。本轮完整合流门禁及最终候选 E2E 无失败。后置项仅既存 npm 开发依赖告警：处理不可信 source map 或对外开放 Vite 开发服务器前另行升级验证；本批未改依赖锁、只生成静态产物。

## 运行基线与待部署候选

当前宿主仍为产品 `a366f2df1510175ad978d009007a2bfa3f6d6e4c`（交付 `e53f73a`）、schema v7：

- 已安装 CLI：`9a8994b0e3111595a0f3d3aa993c6aef5a1cc46a2882c6430b5e45f10b8096f3`。
- 已安装 Guardian（`2f5b87e`）：`14526273e3a9014e4006190a46a4f73ad4d10d2786b9f433196f0acfb0149595`。
- 正式 Web app.js：`c0dc8b55a68baf85e76d1289e852651bef0fcb6b70435d6f37d02f69e6b6ca70`。
- 前后安装文件、Web 8 件、skills、七个在线服务 PID/InvocationID、正式 OAX 28 个 pane 元数据保持。六域仍“可开始工作”：总指挥 G46、Identity G31、Voice G31、Rhythm G29、Pay G33、OpenAgentX G29；Quote G55 保持离线。只有当前 OpenAgentX Worker 的 `/proc/PID/exe` 可读，其余六进程受内核权限限制，未将安装件 SHA 当作本轮逐进程 SHA。

**待部署**目录：`/home/sky/.local/state/openagentx/validation/2026-12-06-engineering-ux/candidate01/`：

| 工件 | 完整 SHA-256 |
| --- | --- |
| `openagentx` | `a7b918e846cfb1b0bb4c05b0d29db489fca26f2d214ca26fe54e7efec3b66916` |
| `oaxctl` | `24e812adf7947a5971ee5a2cb85c02485107c178724ba8e5eadc8f9f14ac49e1` |
| `web/assets/app.js` | `f39347a40c12cc06619a6861a4527d0bc912a4f3981eef95281d2c797fd03ea4` |
| `web/assets/app.css` | `d90390a449567c0d96810684750e20de86eed154f846d5c251e96e44cc52771a` |
| `web.tar.gz` | `81e2e7533b0a734c3eceed59194f4eb2db7529dbdfe7a2a0f9bf86230549dea6` |

`build-manifest.json`、`artifact-manifest.json` 绑定准确产品 commit/tree、Go 1.22.4、构建参数和文件哈希。使用 `-trimpath -buildvcs=false` 避免本机 Go 错取外层仓库 VCS；不依赖错误的内嵌提交标签。HTTPS 与 Native 最终报告的 binary_sha256 均等于上表。

## 历史清单与交付边界

`2026-12-04-resident-ask/SHA256SUMS` 曾纳入仍会演进的 `resident_ask_e2e.py` / 计划，`2026-12-05-oaxops-native-event/SHA256SUMS` 曾纳入 `oaxops` / 测试 / 脚本 / 运维文档。在 `2f5b87e` 基线后查验可见这些源码与当时快照的预期差异；不是证据文件被本批修改。两份历史清单原字节及全部历史结论保留，差异记录为 `historical-source-differences.json`；需要核旧版本源码时使用其原提交。本批新校验单没有上述可变源码项。

证据根目录为 `~/.local/state/openagentx/validation/2026-12-06-engineering-ux/`；`before.json`、`host-after.json`、`readiness-after.json`、`integration-history.json` 分别证明现场保护与历史不变。报告只入库轻量结论/摘要/校验单，原日志、截图和候选保存在本机。提交后的远端回读另存 `git-publish.json`，不把会在提交后产生的回执写入静态校验单。

下一步仅为用户审核源码与候选；**正式部署、服务切换和账号操作须另获授权，本批不执行。**
