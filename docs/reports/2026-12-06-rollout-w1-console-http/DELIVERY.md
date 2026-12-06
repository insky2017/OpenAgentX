# W1 补充：Console 排空、HTTP 工件验证与失败恢复

- 实现提交 `2cd9fe097b37f13e301bd601012bb4a2351e5928`。V 真实大库流程首次在 checking 收到 Observe tasks HTTP 403，尚未维护数据库；本修复逐领域改用既有 Console tasks 完整分页（limit=100、task_id/status），包含离线领域并拒绝重复/异常页，不扩大后端鉴权。
- 新增 `--http-url`，默认 `http://127.0.0.1:18100`。仅允许无凭据的 loopback HTTP origin，直连、不用代理、不跟随重定向；真实 GET `/` 与 `/assets/app.js`，按模式比较当前/候选/回滚工件的字节 SHA256，收据保留每次探测。坏 HTTP 内容已验证触发 Web 回滚并复验旧资源。
- 失败恢复补齐本次原在线且实际已停 Worker，原离线不启动；daemon-only 成功仍要求原 PID/instance/generation，失败恢复如身份变化则记录且原操作保持失败。隔离进程夹具已覆盖 daemon-only/apply 两种坏 daemon 下原 Worker 退出后的恢复，恢复前排空门禁保留。
- 修正 umask0002 夹具默认创建的可写文件，产品检查未放松。全组 25 项中 24 通过、1 失败进一步暴露产品中间目录权限问题：Path.mkdir(parents=True) 不把指定 mode 用于所有中间目录。现改为逐层显式0700，受保护的既有父目录仅按 ancestor 检查，目标 RequirePrivate 不变；对应失败及权限边界共 6 项复验通过。
- 最终测试文件有 26 个唯一用例，未宣称此提交已全组26项通过。首次失败日志和后续复验分文件保留于 `/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w1/console-http-recovery-fix`；旧候选、旧报告及冻结 ADR 未修改。

## 验收边界

本次 Console/调度与失租退出触发由受控进程夹具模拟，真正执行了 TCP HTTP 请求、进程替换、原子目录恢复和 SQLite 文件效果；不能替代真实 OpenAgentX 调度及大库端到端验收。HTTP 非200/重定向、不正确字节、离线领域深分页 queued、重复 task_id、坏 daemon 后原在线恢复均有针对证据。无正式环境写入，无旧候选覆盖。

## 下一步

- 根代理合流并冻结 candidate02，V 显式传入隔离 HTTP 端口，重验最终26项、真实服务全模式以及1.25GB副本维护；旧candidate保持不可变。
