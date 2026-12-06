# 对话载入 W1 前端交付

- 首屏读取按登录会话、频道和浏览器在线状态启动，不等待 SSE open。overview 摘要立即呈现；列表 limit=4，四并发详情独立渐进绘制，终态 limit=0、其余 limit=5。主动展开步骤才请求 limit=60，历史保留 before/live 独立游标。
- App 内存缓存按主体及频道隔离，回切同步呈现并后台校验；终态 updated_at 不变零详情请求。全局 SSE 标记非当前频道缓存；只对待办或未读频道有界预取，最多 2 个频道、每频道 30 秒节流，可取消。
- logout、换账号和所有 API 401 同步清理缓存；请求 Abort 与代际 fence 双重阻止旧结果回写。不引入对话 sessionStorage。全局待办初始化与频道委派索引分离；普通 output/heartbeat 不重拉 overview，有意义事件 500ms 合并。可见页面每 15 秒刷新权威投影，Worker SSE 安全投影即时更新。
- 保留加载更早按钮；向上滚动到顶部附近增量分页，逐条详情升级时保持可见滚动锚。摘要阶段不提供缺版本的任务写操作，原权限、CSRF、幂等、滑动续期和离线写门禁保留。
- 验证：npm test 30 项通过，npm build 通过；Chromium 153.0.8010.12 对话定向 14 项通过、现有角色回归 46 项通过（含移动端 caller）。缓存代际、迟到响应、终态请求数、after_sequence 连续追赶、历史合并及错误游标有定向回归。
- 首次浏览器失败来自夹具请求计数误匹配 delegated_from_agent_id；改用精确参数匹配后复验通过。原失败保留在 `/home/sky/.local/state/openagentx/validation/2026-12-06-dialogue-loading/w1/browser/failure.json`。未发生产品断言失败，未用重试掩盖产品错误。

下一步：

- 将 W1 与 W2/W3 合流，由独立 V 验证真实隔离 HTTPS/API、最终构建与静默续租；本报告只证明源码及 Chromium API 夹具行为。
- 正式部署未执行。无正式服务、库、二进制、Web、tmux 或 skills 操作；角色测试写操作只作用于隔离内存夹具，不生成正式业务任务。

证据与源码：

- 原始证据目录：`/home/sky/.local/state/openagentx/validation/2026-12-06-dialogue-loading/w1/`；最终定向浏览器 `browser-final/summary.json`、角色回归 `roles/browser.json`、npm 日志 `npm-test-final.log` / `npm-build-final.log`。
- 基线：`b3c6a7073674e4e9f87f442c095a8c041aac78de`。最终源码 Git 对象见 `summary.json.source_objects`，报告随本批独立提交交付。
- SHA256SUMS 仅列本批静态报告及外部不可变证据；在本目录执行 `sha256sum -c SHA256SUMS`。
