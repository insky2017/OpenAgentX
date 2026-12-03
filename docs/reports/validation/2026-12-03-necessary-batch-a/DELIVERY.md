# Batch A 仓库上下文与模板整理

## 验收范围

- AGENTS.md 至多 5000 字节，保留现行基线、执行规则、证据与导航，历史流水全文可追溯。
- 退出活动队列的计划与旧账本可从归档阅读，冻结 ADR、设计和既有证据保持原字节，原来有效的文档链接仍可达。
- 三个测试身份独立存放并能通过当前测试读取。用户级四个 systemd 单元使用安装名，历史系统级模板单独存放；静态校验和实际模板解析均在工作树内进行。
- 忽略可再生的本地缓存和测试产物；提交新的轻量清单、摘要和本报告。仓库整理不更改本机安装、运行服务或业务数据。

## 交付与复核

- 从 `876b06c` 的 AGENTS.md 搬出完整[历史发布流水](../../RELEASE-HISTORY.md)。去除 Markdown 链接目标后，历史段落逐字比对一致。现行指南 4982 字节，保留 23 条规则、基线与证据约定。
- [计划目录](../../../plans/README.md)保留五份 12 月计划。其依赖为当前能力、冻结 ADR 或既有研究；未引用 8–10 月未决步骤作为实施前置。85 个历史文件、3 个旧验证账本迁入[归档](../../../plans/archive/README.md)，去除链接目标后全文逐一相等。删除旧活动指针。归档索引列明 ADR-008 的 WAIT 与 ADR-006 的未完阶段。
- 冻结文件引用的四个旧地址保留定位页，分别为 [ADR-001 实施](../../../plans/2026-08-30-openagentx-adr-001-implementation-plan.md)、[ADR-001 测试](../../../plans/2026-08-30-openagentx-adr-001-test-plan.md)、[ADR-009 实施](../../../plans/2026-09-19-openagentx-adr-009-implementation-plan.md)、[ADR-006 实施](../../../plans/2026-09-22-openagentx-adr-006-implementation-plan.md)。历史命令、源码摘要及运行记录中的路径按对应历史 commit 复核。
- 三个[测试夹具](../../../../testdata/agents)完成迁移。比对三个 identity 的角色与工作区、verification-runner 的 Runtime 工作目录，原解析位置保持。Go 的 TestFakeMultiTurnFixtureLoads 通过。首次 shell 缺少 go，加载本机 Go 1.22.4 后复验通过。
- [systemd 模板](../../../../deploy/systemd/README.md)四个用户单元、两个历史系统单元与迁移前逐字节相等。模板 shell 断言、bash 语法和 systemd 255 的四单元 `--user verify` 通过。安装指南已补充询问 socket 的安装和启用入口。
- 基线 6717 个受保护文件（含九份冻结 ADR、既有 evidence、SHA256SUMS 与 docs/design）无差异。全仓受版本管理 Markdown 的相对文件链接及十项 ignore 案例均已核查。[结构化摘要](summary.json)与[文件校验和](SHA256SUMS)用于复核。本批未执行安装、服务重启、业务任务或全仓 Go 回归。

原始命令结果与逐项导航记录位于 `~/.local/state/openagentx/validation/2026-12-03-necessary-batches/batch-a/`；本批摘要记录相应文件名与 SHA-256。
