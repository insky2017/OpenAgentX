# 移动优先对话指挥台

- 产品提交 `23a0eec`，复审修正 `29c4f01`，分支 `codex/mobile-command-chat`，基于 `5e3cd58`。页面沿用 v6 HTTP 接口，打开后直接进入专家对话。同一浏览器标签页按登录用户和专家保存草稿、模式及关联任务，重载后可继续编辑。
- 1440×900 的真实 Chrome 经隔离 v6 daemon 和 Codex 完成两轮工作。390×844 触控模拟完成补充、验收、历史筛选、停止、抽屉和离线恢复。手机输入栏实测 68 px，四个顶栏操作均有 44 px 宽的点击区域。[桌面](evidence/after-desktop.png) · [手机](evidence/after-mobile.png) · [尺寸实测](evidence/final-checks.json)
- 真实写入使用 CSRF 和幂等键。服务接受后丢失响应，手动重试得到相同任务；移动端离线期间及恢复后没有自动业务 POST。[丢失响应与重试](evidence/final-checks.json) · [移动操作](evidence/mobile-journey.json)
- 隔离验收使用独立安装目录、数据库、UDS、回环 TCP 端口、临时用户和专属 Worker。实测数据库 schema v6，隔离 daemon 工件为 `231ea0fd…`。[运行来源与 SHA-256](evidence/provenance.json) · [测试进程退出记录](evidence/cleanup.json)

## 正式上线

Step 2 收口后，以 `4bb290a` 将已验分支合入 `main`。主工作树再次通过 `npm test` 与 `npm run build`。仓库 `web/dist`、独立工作树的验收产物、daemon 配置的 `~/.openagentx/web` 和本机 HTTP 实际返回的 8 个文件，SHA-256 逐个相同。静态目录通过原子交换切换，旧版本保存在本机私有发布目录。[工件和服务读回](evidence/production.json)

两个全新 Chromium 浏览器分别从回环入口和公网 HTTPS 打开登录页。两侧均加载新版 JavaScript、CSS 与 Service Worker，匿名会话和总览 API 均返回 401。切换前后 daemon、5 个 Worker、6 个 thread、8 个受管 pane、schema 6 和 158 Task / 158 RunAttempt 逐项一致。登录后的派发、审批与停止在隔离 v6 中验证。[公网登录页](evidence/public-login.png) · [访问指挥台](https://agentx.oneaxe.cn)

## 页面与协议验收

| 用户操作 | 观察与证据 |
| --- | --- |
| 打开与换频道 | 总指挥和多个专家就绪时默认进入总指挥。停止隔离总指挥后，新浏览器选择 API 列表中首个就绪身份专家。手机端总指挥、行情分别保留各自草稿。[首次选择与草稿](evidence/mobile-journey.json) · [离线目标回退](evidence/final-checks.json) |
| 发送、继续追问与验收 | 桌面在身份频道以默认“执行”创建任务，Codex 返回中文并收到“接受结果”。从气泡继续追问，切换“问答”，POST 带原 `parent_task_id` 和 `continue_context:true`，子任务内容读回确认服务附加了原上下文。子任务结果点击“需修改”后收到拒绝回执，输入框关联到该任务。[请求、DOM 与回执](evidence/desktop-journey.json) |
| 查看事实终态 | 身份频道真实 Codex `gpt-6-astra` 两个 Run 均 succeeded。同一隔离 Worker 第一项 mutation 因业务效果待核验，Task 为 uncertain；第二项 query 的 Task 为 succeeded，依据为 query_result_delivered。两个用户决定分别记录到对应 Run；页面保持原 Task 状态。[只读账本](evidence/ledger.json) |
| WEB-03/04，多轮和等待输入 | 行情频道使用正式 Worker 和可控两轮 Runtime。第一轮结束后 Task 仍 waiting_input，页面显示“等待你补充”；待办直达该任务，补充走带当前版本的 messages 接口，第二轮完成。验收记录绑定 API 倒序列表的第一项即最新 Run。指令、补充、每轮回复分别按时间显示，任务步骤和原始诊断可独立展开。[触控操作与两轮版本](evidence/mobile-journey.json) · [展开步骤](evidence/mobile-steps.png) |
| WEB-05，连接和离线 | 仅首个 overview 被注入一次 503，其余请求都到真实 daemon。页面自动退避恢复 overview 并建立 SSE。再通过 Chromium 断网，禁用发送，保留草稿；恢复后使用最后确认的 `after_sequence=380` 重连，写请求数量持平。实现的重试延迟从 750 ms 增至最多 15 s。[请求、流事件与游标](evidence/mobile-journey.json) · [离线界面](evidence/mobile-offline.png) |
| WEB-06，气泡内审批 | 支付频道的隔离 Worker 通过正式协议产生 native 审批，浏览器在对应气泡各批准、拒绝一次。两项 decision 均 applied，Mailbox 均 accepted 且 attempts=1。测试 Runtime 只生成审批并消费决定，未执行支付业务。[界面](evidence/inline-approval.png) · [HTTP](evidence/approval-journey.json) · [Worker 回读](evidence/approval-worker.log) · [账本](evidence/ledger.json) |
| 停止与重试 | 手机在真实 Codex 任务上点击底栏“停止”，cancel 携带当前任务版本，最终 Task canceled。另一次正式创建已成功后，浏览器主动丢弃响应；手动再次提交使用相同幂等键，两个回执 ID 相同，按唯一内容查询只存在一项任务。[实际停止记录](evidence/extra-journey.json) · [幂等读回](evidence/final-checks.json) |
| 历史、网络与内容 | 历史抽屉按内容、状态和专家查询，点选后回到准确任务。网络设置抽屉读到真实配置目标。注入普通 Markdown、外链、图片和一段惰性 HTML 后检查 DOM，外链包含 noopener，图片被隐藏且没有网络请求，HTML 标签未生成对应 DOM 元素。技术编号和版本在诊断中可查。[历史](evidence/mobile-history.png) · [内容与诊断](evidence/extra-journey.json) |
| 会话与 PWA | 这台 v6 daemon 的新登录期限实测 336h。沿用原 useSessionActivity；项目独立 TLS/SQLite 浏览器夹具以 264h 有效旧会话实测续期、CSRF 连续、Cookie 属性、重载、后台不续期及撤销回登录；该 HTTPS 夹具来自本分支 Go 源码，schema v7。阈值等号与并发撤销另用现有集成测试。隔离 PWA 已注册 SW，cache 包含 shell，API 缓存条目为 0。[HTTPS 实测](evidence/session-https.json) · [边界测试](evidence/session-boundary.log) · [PWA](evidence/mobile-journey.json) |

改版前的实际首页和任务入口分别保留了桌面、手机截图。[旧桌面首页](evidence/before-desktop.png) · [旧桌面任务入口](evidence/before-workbench-desktop.png) · [旧手机首页](evidence/before-mobile.png) · [旧手机任务入口](evidence/before-workbench-mobile.png)

## 复审修正

- `29c4f01` 将任务完成依据移入“执行步骤与输出 → 诊断详情”，默认对话隐藏该字段。390×844 触控 Chromium 在真实 v6 查询结果上展开后读到 `query_result_delivered`。[实际诊断](evidence/mobile-completion-basis.png)
- 每个用户的标签页草稿按专家分别保存。选择补充或追问时只保留关联任务和类型，发送时仍需从服务获取当前状态与版本。切换两频道再重载，文本和问答意图都恢复，新增 POST 为零。退出当前用户后只清其草稿键，重新登录两频道为空；浏览器禁止 Storage 时切频道仍能保留内存草稿。此次复验只开启临时 v6 daemon 读取现有隔离库，未启动 Worker 和模型。[浏览器断言](evidence/draft-reload.json) · [定向脚本](fixtures/draft-reload.mjs)

## 首次失败与验证边界

- 旧浏览器夹具选用的 `gemini-3.7-flash-low` 已从本机 AGY 模型目录移除。使用 AGY 当前模型后，第一项得到中文回复，第二项外部服务报告地区不可用，Task 为 uncertain。该尝试保留；独立 Codex Worker 的两轮真实执行另有完整回执。[首次记录](evidence/first-attempts.json) · [AGY 实测](evidence/agy-journey.json)
- 验证脚本首次提前读取 still-running 的投影；修正等待条件后继续读取原任务。另一项验证在浏览器中主动 GET session 导致 CSRF 轮换，后续写入被拒绝。复验改从首次登录响应读取截止时间。[第一次过早读取](evidence/desktop-fixture-early-read.json) · [CSRF 拒绝](evidence/extra-fixture-csrf.json)
- 真实 Codex 任务限定为对话回复。等待输入与 native 审批分别使用可控 Runtime，认证、Worker API、SSE、版本及事务均为真实实现。未覆盖实体手机软键盘、操作系统级 PWA 安装、长时间锁屏或生产用户流量。浏览器禁用或限制 sessionStorage 时，草稿在当前页面内回退为内存保存。

## 复现与核验

- Web 工作树执行 `npm --prefix web test`（23 项状态测试与安装入口检查）、`npm --prefix web run build`。已确认冻结 ADR 无 diff。[测试输出](evidence/web-test.log) · [构建输出](evidence/web-build.log)
- 使用新的私有目录和独立端口；本机验收复用了 `scripts/e2e/agy_live.py` 的 CLI 初始化、网络测试与发布、精确 PID 清理，以及项目 TLS 浏览器夹具。浏览器使用 agent-browser 所带 Playwright Core 和 `/usr/bin/google-chrome`，所有隔离浏览器均已关闭。[运行步骤与夹具](fixtures/README.md)
- 校验脱敏资料可在本目录执行 `sha256sum -c SHA256SUMS`。本机原始调试目录在该独立 worktree 的 `web/node_modules/.oax-validation-20261202/`，权限 0700；只将白名单字段、截图与脱敏进程事实纳入 Git。已清除测试时复制的个人 Codex 认证文件。
