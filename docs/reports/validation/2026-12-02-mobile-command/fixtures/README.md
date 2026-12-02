# 隔离浏览器验收复现

需在独立工作树操作。准备可被本地账户正常使用的 OpenAgentX v6、Codex、AGY 和 Chrome；浏览器可用 `AGENT_BROWSER_PACKAGE` 指定已安装 agent-browser 的 package.json。脚本仅访问新夹具生成的回环地址。开发机在 `web/` 中按锁文件安装依赖，再执行 `npm --prefix web run build`。

1. 在工作树根创建权限 0700、名称为 `.validation-private` 的空目录，将本目录脚本复制到该目录，将 `approval.go.txt` 复制为 `.validation-private/approval.go`。在全新环境分别运行 `python3 .validation-private/setup.py`（初始化 v6 daemon、AGY 及可控行情 Worker）、`go build -o .validation-private/approval-worker .validation-private/approval.go`、`python3 .validation-private/start-approval.py` 和 `python3 .validation-private/start-codex.py`。其中继承代理、模型及 agent-browser 安装路径为本次实际开发机输入，可按权限和本机配置调整。Codex 使用独立 CODEX_HOME、state 及 workspace。
2. 在仓库根调用 `node .validation-private/browser.mjs .validation-private/fixture <证据目录> desktop`，接着按相同参数运行 `mobile`、`approval`、`extra`。输出目录须预先建立。每组均通过 UI 登录。mobile 单独注入一次 overview 503，extra 从隔离会话登录响应读取期限；approval 使用真实 Worker 控制循环配合可控 native 审批 Adapter。行情脚本的等待输入序列有限，完整重复应从新夹具开始。
3. 为复验总指挥离线回退，在本次夹具保存的 `processes.json` 中只选标签 `worker` 的 AGY 进程，使用 `scripts/e2e/agy_live.py` 的 `owned_stop` 根据记录的 PID/starttime 停止，等待 overview 读到离线。在此状态下执行 `node .validation-private/final-check.mjs .validation-private/fixture <证据目录>`。该脚本额外用真实 HTTP 已提交回执注入一次浏览器丢响应。
4. 真实 HTTPS 续期沿用 `internal/persistence/sqlite/web_session_browser_test.go`。用新的绝对路径设置 `OAX_WEB_BROWSER_DIR` 后启动 `go test -count=1 -run '^TestWebSessionBrowserHarness$' -timeout 16m ./internal/persistence/sqlite`；夹具写出 server.json 后执行 `PLAYWRIGHT_CHROMIUM_EXECUTABLE=/usr/bin/google-chrome PLAYWRIGHT_MODULE_ROOT=<agent-browser安装目录> node scripts/validation/web_session_browser.mjs <夹具目录>`，结束后在夹具目录创建 stop 文件。
5. 收尾用 `python3 scripts/e2e/agy_live.py --cleanup .validation-private/fixture`，核验返回的 PID/starttime 退出状态，再移除测试目录复制的 `isolated-codex/auth.json`。原始目录保存受限权限，回执、Cookie、密码、完整 fencing 凭据不进入证据目录。改版前截图使用 `before.mjs` 配旧 Web 构建与独立 v6 夹具生成。

仅复验草稿和完成依据时，可复用含已验证身份与查询结果的隔离 v6 数据库，启动独立 daemon、端口及 UDS，无需运行 Worker。执行 `node fixtures/draft-reload.mjs <回环URL> <私有夹具根> <证据目录>`（按当前位置调整脚本路径），脚本读取隔离登录密码，检查两个频道、重载、退出、Storage 禁用和诊断字段，整轮控制面写入数应为零。
