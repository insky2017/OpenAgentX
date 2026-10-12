# 原生 pane 领域标题修复

## 范围与验收

- 用户确认执行：将固定文案改为 `OAX · <agentID> · Codex 原生终端`，覆盖 Fleet 创建及 `agent open --native` 重开入口。
- 仅刷新已绑定的六个原生窗口；保持 Worker、thread、window/pane、窗口名称及普通窗口配置。Console 和调度不变，不运行模型业务任务。
- 验收采用既有隔离真实 tmux 测试、候选工件边界验证，以及正式安装前后进程、绑定、配置快照。标题写入失败仍只告警。
- 安装候选限定为已安装源码 `5e82727a7b7e88192417faa4d209ab244b2a4e31` 加本次标题补丁；main 已合入但未部署的新会话/schema v7 功能不纳入本次安装。
- 如目标 Agent/window/pane 或安装工件变化，停止对应写入并核实；不通过重启或重放任务修复显示。

## 结果

已修复、安装并原位刷新六窗，Asia/Shanghai 时间 2026-10-13 04:12 完成安装后快照。两个原生入口共用 `NativeTerminalLabel(agentID)`；既有标识符校验防止 tmux 格式注入，标签失败仍只告警。Console 分支不变。

| Agent | 原 window / pane | 实际顶栏 |
|---|---|---|
| openagentx | @8 / %11 | OAX · openagentx · Codex 原生终端 |
| oneaxe-voice | @11 / %17 | OAX · oneaxe-voice · Codex 原生终端 |
| rhythm | @28 / %55 | OAX · rhythm · Codex 原生终端 |
| pay-service | @27 / %54 | OAX · pay-service · Codex 原生终端 |
| quote-service | @3 / %3 | OAX · quote-service · Codex 原生终端 |
| identity-service | @30 / %60 | OAX · identity-service · Codex 原生终端 |

原因是 `e22e4a8` 引入的原生说明没有领域标识，`562d463` 又让原生打开路径在绑定时重写该文案，覆盖了旧快照中的身份标题。本次没有修改 window 名称。

## 工件与验证

- 已安装 CLI SHA-256：`b21551dde2d8b1f68e570392c6baff552cff8ab4b6fbba15bf7bbe85fcdc58da`；来源是上述已安装基线加[精确补丁](evidence/title.patch)。[源码清单](evidence/source-manifest.json)绑定全部 322 个构建输入及命令；使用 `-buildvcs=false` 避免错误继承外层仓库版本。[构建结果](evidence/candidate-build.json)。
- main 相关两包既有测试通过；候选源码的五项聚焦测试由独立代理通过，包括真实隔离 tmux 创建/复用、精确身份、pane 保留、标签失败与恢复。候选 CLI 无 `new-session` 入口，schema 源码仍为 v6。[独立核验](evidence/independent/result.json)、[测试输出](evidence/independent/focused-tests-explicit-go.log)。
- [正式安装结果](evidence/installation-result.json)及[前](evidence/before.json)/[后](evidence/after.json)快照证明七服务 PID/starttime、六域 Worker instance/generation、thread、配置和原生 pane/进程保持。全部窗口 pane 列表及其他选项保持（目标窗口比较排除本次标题和 Runtime 可正常变化的 `@oax_state`），全局窗口选项未变；overview、oaxops 和普通窗口未修改。
- [部署后独立读回](evidence/independent/live-verification.json)确认当前 CLI SHA、六窗准确标题及身份；45 个 pane、26 个窗口的比较范围均符合上述不变量。
- 只替换 CLI 文件，无服务重启。运行中的 OpenAgentX Worker 仍为旧 SHA `4c448f6e…16f39`；其他服务 `/proc/exe` 受内核权限限制，以 PID/starttime 证明连续性，不宣称其工件升级。安装操作不写数据库、不派发模型任务；本次真实边界为 tmux 显示，原生入口集成测试使用 Bridge seam，不称为模型 E2E。
- 首次主测试因 `umask 077` 使三项宽权限夹具失效；测试子进程改为 `umask 022` 后通过。首次独立测试因 PATH 未找到 Go 未执行，改用绝对路径后通过。源码准备首次继承外层 Git 导致补丁被跳过，由字节断言阻止构建，建立隔离 Git 目录后应用成功；三项首次记录均保留，未放宽产品行为。

全部证据校验见 [manifest](evidence/manifest.json)。原 CLI 备份及完整候选源保留在本机 `~/.local/state/openagentx/validation/2026-10-13-pane-agent-label/`，不入库。
