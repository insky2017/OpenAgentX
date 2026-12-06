# W3 动态频道与领域路由交付

- 源码提交：`bbf23f1005a940caddc5a3a7f242760534be5a97`；基线：`42765c3178763df08565e6bcb00104836479a392`。独立分支 `rollout-dynamic/w3-20261206`，未部署或写正式运行环境。
- Web 消费 normal SSE 的安全 agent 对象，秒级加入频道；按 version 抵御旧事件与晚到总览覆盖，未核就绪先显示不可派单。空频道显示职责摘要，既有排序、URL、选中频道、草稿和主体隔离继续沿用。
- ROLE 以 `agent list --json` 为权威目录，保留常见六域参考，查事实 ask、派行动 dispatch。新增负责人先提草案，经用户审定由本机 human owner 执行。README/架构同步动态 create/list、oax-rollout 日常确定性运维和 Guardian 疑难处置边界。
- `npm test` 31 项 Node 断言及 PWA 安装源码检查通过；生产构建通过。真实 Chromium 153.0.8010.12：动态频道 89 项、原 caller 权限 46 项、原对话缓存 14 项通过；无渲染异常，截图核对手机和桌面无横向溢出。
- 动态场景为 390×844 触控与 1280×900 桌面，各 owner/caller/viewer：1.5 秒内新频道出现、旧总览竞态、摘要版本更新、未就绪保持、排序/URL/草稿、离线禁写和重连、注销/401 清空。owner 对新频道提交、caller 仅总指挥、viewer 无写控件；原权限脚本另覆盖 caller 派单/补充/追问、operator 审批 CAS 与只读网络设置。

## 验收边界与证据

本批是 **真实浏览器 + 隔离 HTTP/SSE 协议夹具**，不是正式注册或 HTTPS 端到端证明。未新增后端权限。真实新注册、HTTPS 认证/SSE、常驻总指挥发现并 ask/dispatch 及 Worker 生命周期，交由合流后独立 V 验收；在此之前不称完整上线通过。

证据根目录：`/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w3`。原始 stdout/stderr 日志、结构化结果和截图的路径/完整 SHA-256 见 `summary.json`。清单仅覆盖本批静态报告、摘要和该目录不可变文件，不引用源码路径；报告目录内 `sha256sum -c SHA256SUMS` 退出 0。

可复现入口（当前 worktree 的 web 目录）：

```bash
npm test
npm run build
node scripts/test-dynamic-agents-browser.mjs /private/evidence/dynamic
node scripts/test-caller-browser.mjs /private/evidence/caller
node scripts/test-dialogue-browser.mjs /private/evidence/dialogue
```

环境：Node `v22.23.0`；`PLAYWRIGHT_MODULE_ROOT=/home/sky/.npm/_npx/e41f203b7505f1fb/node_modules`；`PLAYWRIGHT_CHROMIUM_EXECUTABLE=/home/sky/.cache/ms-playwright/chromium-1243/chrome-linux64/chrome`。浏览器不接真实账号、不调用模型；随机夹具密码和 Cookie 仅驻进程内，结果不含认证值。既有两个浏览器回归命令设 180 秒总超时；动态脚本各 DOM 操作和竞态门闩为 7 秒上限。临时依赖软链已移除，夹具服务器和 Chromium 由 finally 关闭。

首次失败/复验：产品断言无失败、超时或盲重试。环境准备遇非交互 PATH 不含 Node 与相对目录不匹配，改用既有 nvm 路径及明确工作目录，未触及正式环境。首轮动态浏览器通过后补保守未就绪占位，重新构建并跑完整动态场景通过；测试脚本最后仅给竞态门闩补 7 秒上限，`node --check` 通过。原始各轮日志均保留。

下一步：

1. 主代理合流 W1/W2/W3，核对实际 CLI help 与文档参数。
2. V 完成真实 HTTPS 注册、总指挥路由和权限组合验收。冻结 ADR、历史 DELIVERY 与旧清单不修改。
