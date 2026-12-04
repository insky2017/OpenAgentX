# Web 指挥台 caller 派单

- 总指挥频道支持派单、向运行中或等候补充的任务追加消息，以及从已结束任务继续追问。有任务执行时，caller 输入框仍显示发送。其他频道显示“当前账号仅可向总指挥派单”并保留对话和历史查看。
- 频道、待办抽屉均保留审批的只读详情。caller 看不到批准、拒绝、任务停止、验收与网络配置写入控件。owner 和 operator 保留原控制权限，viewer 保留原只读表现。
- Node v22.23.0、npm 10.9.8。隔离工作树通过 `npm --prefix web ci --offline --no-audit --no-fund` 安装锁定依赖。`npm --prefix web test` 通过 16 项任务状态测试、7 项网络配置测试及 PWA 安装入口检查。`npm --prefix web run build` 构建成功，Vite 8.2.2 处理 271 个模块。
- 真实 Chromium 153.0.8010.12 在 412 × 915 触屏视口完成 caller 交互，并以桌面视口核验 owner、operator、viewer，最终通过 36 项断言。记录覆盖登录、双频道和待办抽屉、配置详情、草稿切频道与刷新、离线阻止发送、SSE 重连及三类写入。服务实际收到 caller 三个 POST，检查了收件频道、父任务、补充消息版本、CSRF 与幂等键。owner 和 operator 各向行情频道发送一次。两张移动端截图已目视检查。
- 浏览器加载本批真实构建产物，HTTP、EventSource 和触控事件均经真实浏览器；会话、任务与命令回执来自测试脚本的隔离 loopback 夹具。服务端权限、任务持久化、Runtime 执行、PWA 安装及正式服务均未在此浏览器轮次验收。冻结 ADR Git 树为 `45a944a859ddbd403f81de93bcc5e95f8a5d8fcb`，与工作树基线一致。
- 首次用系统 Chrome 143 访问隔离 HTTP 端口出现 `net::ERR_ACCESS_DENIED`，退出 1。复验改用缓存的 Chromium Headless Shell，并仅对该测试进程清除代理环境、设置 loopback 直连。复验及最终脚本复跑均通过，退出 0，测试服务及浏览器已关闭。现场未提供 Chrome DevTools MCP，浏览器驱动为 Playwright Core 1.62.1。

复跑使用下列命令。依赖目录和 Chromium 路径按机器环境调整。

```sh
export PATH=/home/sky/.nvm/versions/node/v22.23.0/bin:$PATH
export PLAYWRIGHT_MODULE_ROOT=/home/sky/.cache/codex-runtimes/codex-primary-runtime/dependencies/node/node_modules
export PLAYWRIGHT_CHROMIUM_EXECUTABLE=/home/sky/.cache/ms-playwright/chromium_headless_shell-1243/chrome-headless-shell-linux64/chrome-headless-shell
(
  unset http_proxy https_proxy all_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY
  export no_proxy=127.0.0.1,localhost NO_PROXY=127.0.0.1,localhost
  timeout 90 node web/scripts/test-caller-browser.mjs "$(mktemp -d)"
)
```

初轮 29 项断言通过后，截图复核发现无审批权限的 caller 仍在气泡中看到“等待你审批”。现已将 caller 的频道气泡、置顶待办、待办抽屉、子任务、历史列表与状态筛选统一显示为“等待审批”。新增 7 项浏览器断言覆盖两频道、待办及历史，核验 owner 和 operator 继续显示“等待你审批”。最终构建、测试、逐项断言和移动截图位于下列目录的 `approval-copy/` 子目录，首轮证据原样保留。

原始日志、写入字段、逐项断言及截图保存在 `~/.local/state/openagentx/validation/2026-12-04-four-ux/web/`。原始证据与构建工件的 SHA-256 见 [summary.json](summary.json)。
