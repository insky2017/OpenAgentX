# 初始管理员密码恢复与指挥台原会话交接

2026-12-15，隔离验收通过。以 `d11741b` 为基线，本机恢复见 `590906321840384546c98ffce268d05a51ef4dfc`，指挥台交接及集成源码见 `64916ea69f6b093f3a983d1a174836f461f54a70`。保留 schema v8。未上线，未重置真实密码，未交接真实负责人。

## 使用与权限

- [忘记初始管理员密码](../../../../README.md#忘记初始管理员密码)时，安装账号在独立前台终端执行 `openagentx user reset-password`。确认账号，隐藏输入两次新密码。事务复核初始管理员与密码版本，撤销该账号的 Web 会话、CLI 令牌和 MCP 应用授权。网页仅提示恢复步骤。
- [指挥台交接](../../../operations/codex-agent-entry.md#在指挥台确认)适用于本机已确认的 `history=current` Codex 原会话。初始管理员在 **待办 → 负责人接入** 预检、核对并确认。登录满 5 分钟须复核密码。预检有效期 5 分钟，仅限当前网页会话与这份准备资料。无通用 Web 注册入口，不接受前端指定的配置、路径或命令。
- 登记和启动分步核实。失败保留原回执，先查状态再重新预检。只允许启动目标现有用户单元，不写服务模板。原写者归属不明、冲突或原会话忙碌时拒绝交接。禁止由模型代确认。

## 验收

| 检查 | 结果与证据 |
| --- | --- |
| Go 1.22.4 | `go test -count=1 ./...` 44 个包通过，8 个包无测试。`go vet ./...`、`./scripts/check-legacy-control-paths.sh --release` 均退出 0。`0002` 下再测 6 个相关包通过。见 `logs/go-all.log`、`logs/go-vet.exit`、`logs/release.log`、`logs/go-owner-final.log` |
| 鉴权与事务 | 4 个关键用例在 `-race` 下通过。覆盖重置回滚、过时登录签发、CLI 与 MCP 撤销、路径拒绝、登录时长与限速、交接前退出或 CSRF 轮换、原线程唯一归属。见 `logs/go-race-owner.log` |
| Web | `npm --prefix web test` 两组 24 + 7 项及 PWA 检查通过，生产构建退出 0。见 `logs/npm-test-final.log`、`logs/handoff-integrated-build.log` |
| [密码与交接端到端验证](../../../../scripts/validation/owner_handoff_e2e.py) | `web04` 新登录，`web03` 实等 301 秒再验证密码。隔离 PTY 隐藏输入，旧密码与旧 Cookie 返回 401，另一账号仍为 200。HTTPS 实测权限、预检后忙碌、配置变化、重复提交和跨登录拒绝。各见 `result.json` |
| 真实浏览器 | Chromium 153.0.8010.12，手机 390×844 触控与桌面 1280×800。仅管理员可见，断线不提交，首次启动故障显示已登记待核验，原回执重检后就绪并进入频道。两次各 14 项，见 `web0{3,4}/browser.json` 和同目录截图 |
| [原终端路径回归](../../../../scripts/validation/join_handoff_e2e.py) | 共享写者 17 项，独立写者 13 项均通过。见 `logs/cli-shared-03.json`、`logs/cli-dedicated-03.json` |

两条网页链路都核实一次登记、一个 Worker、原线程与共享后台 PID 和锁 inode 保持、旁路线程空闲、无新增任务或隐式模型轮次、`ready=true` 且 `can_start_now=true`。使用真实控制中枢、SQLite、Worker 与 Codex CLI 0.177.4。隔离用户服务适配器启动进程，模型使用本地确定性 Responses，浏览器禁用 Service Worker。未验证正式 systemd、外网、真实第三方应用重新授权或线上草案。

早期复验记录保存在 `logs/`。已处理首次 Go 热注册夹具不匹配、OAuth 测试授权参数及事务错误断言、PTY 提示等待超时、HTTP 测试客户端重复进入问题。首个共享后台用例因临时二进制权限 0775 被拒，修正为 0755 后重新验证，未放松生产校验。

## 本机证据与上线边界

私有目录为 `~/.local/state/openagentx/validation/2026-12-15-owner-handoff/`。在此目录运行 `sha256sum -c verification.sha256` 核对 32 项记录，在 `candidate/` 运行 `sha256sum -c SHA256SUMS` 核对 9 个工件。按提交重建后逐一比对相同，见 `logs/recheck-hashes.log`。

| 项目 | SHA-256 |
| --- | --- |
| `candidate/openagentx` | `acb3ca70219264847289acc02fc67d7d9bf15bb18f05e1479da81820ce77f4aa` |
| `candidate/web/assets/app.js` | `ea6f39268c9a36a0591f0b944985db6dd5761ac36973571159b4faaa7c4ebded` |
| `candidate/SHA256SUMS` | `6f1f7e71a04e7765b0544b793cd3d6cea26db5f25409da2c555439fa366731c9` |
| `verification.sha256` | `5b0226e5f8d884d7871bab9bc3add16381c69f928637c5f497252cdaf92a5980` |

本机 v7 安装切换前需另行批准并完成[离线升级](../../../operations/deploy.md#从-schema-v7-升级到-v8)。本次未变更正式服务、原生窗口、技能、安装件或接入状态。
