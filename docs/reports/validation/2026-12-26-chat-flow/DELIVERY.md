# 指挥台聊天流减负

- 基线 `51ef27a`，前端提交 `bdeb307086ef7cd1ccdd1c8fb2d0c7e2bec2dedb`。事后验收表单、旧横幅和终态操作行已移除。直接在输入框继续对话，引用旧记录可展开答复的“原文与复制”。
- “已回复”只说明已收到正文。仅对执行成功、有非空白回复的 uncertain 任务显示，AGY 初始化失败和已找回应答优先。诊断详情保留原状态、完成依据与错误。未修改 Go、API、权限与状态机。
- 两种 umask（0002、0077）各跑前端测试与构建、panel 包非缓存测试、全仓 vet、发布门禁，10 项退出码均为 0。命令、日志哈希和工件清单见 [checks.json](checks.json)。
- 隔离 HTTPS 实测使用候选包、独立 SQLite、真实控制中枢与 Chromium 153。手机 390×844 触控 owner 批准，桌面 1280×800 operator 拒绝。两端各执行补充、停止与引用，8 次写入均返回 200，引用携带原任务 ID 和 continue_context。检查了已回复和诊断、无正文、失败、取消、AGY 初始化失败、caller 频道限制、viewer 只读和页面宽度。
- 初始任务和 Run 为隔离样本，Worker 使用协议夹具，未发模型请求。另用浏览器接口夹具验证历史验收隐藏、审批冲突与防重复、角色权限和离线重连。已找回复用状态分支测试，未在真实服务上重演找回。
- 证据位于 `~/.local/state/openagentx/validation/2026-12-26-chat-flow/`。截图和交互记录在 mobile、desktop 及各自的 -errors 目录，浏览器夹具记录在 caller01、engineering01，门禁日志在 gates01。根目录可运行 `sha256sum -c evidence.sha256`。candidate/ 已通过 oax-deploy 格式与文件哈希校验，二进制与上一批逐字节一致。
- 未部署，未操作正式数据库。前后只读核对控制中枢和 11 个后台的 PID、InvocationID，安装件、Web 文件和未跟踪审计文件哈希一致。冻结 ADR 和历史验证目录无改动。
