# 方案与演进索引

当前行为见[现行架构总览](../ARCHITECTURE.md)，实际安装见[发布流水](../reports/RELEASE-HISTORY.md)。下列方案记录各阶段边界，不表示仍待实现或已全部部署。

- [双模组织与通信、显示解耦方向](2026-12-01-agent-organization-direction.md)
- [本机认证与远程会话](2026-12-01-step1-auth.md)：同 UID UDS 免登、14 天节流续期；首次按 v6 独立上线，当前主线为 v7。
- [常驻询问契约](2026-12-04-resident-ask.md)：当前 `openagentx ask` 进入目标主 thread，忙时排队、离线拒绝；已随 `a366f2d` 纳入宿主基线。
- [Codex 原生直连与恢复](2026-12-03-native-direct.md)
- [Step 3 总指挥](2026-12-03-step3-orchestrator.md)
- [多编排者、内置 OAuth 与智能路由](2026-12-12-mcp-oauth-router.md)
- [一键全量重新部署](2026-12-12-oax-deploy.md)
- [执行证据、请求恢复、网络重核与会话交接](2026-12-15-reliability.md)

## 已替代的询问路径

- [Step 2 独立只读沙箱询问](2026-12-02-step2-ask.md)：当时以临时 `codex exec` 执行，已被常驻询问替代，不是现行 ask 的兜底。原方案与验收保留；当前只读为提示词约束，不继承该旧路径的 OS 沙箱承诺。

8–10 月的计划及旧验证账本已移至[历史计划索引](archive/README.md)。冻结 ADR 和设计文件引用的四个旧地址保留文档定位页。各批实际安装和验证范围见[发布流水](../reports/RELEASE-HISTORY.md)。
