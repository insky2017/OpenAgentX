# 首个统一候选的真机结果

- 工件 `3670bc0e…` 上五个目标域均以原 thread 返回。Identity G25、Voice G25、Rhythm G23、Pay G27 恢复各自原 pane。总指挥无前台，先在 G38 正式建立网络基准，再单独执行一次普通 systemd restart；G39 未调用 owner resume 即恢复可开始工作，Journal 3088413 记录从 G38 到 G39 的继承网络复验。各 Worker 进程、实际 writer、原前台及所有者在 64 秒双采中一致。[操作](operations.json) · [普通重启](normal-restart.json) · [官方 gate 和双采](readback.json)
- Pay 独立发布问询成功，经最终 stdout 核对三个字段和原始源码路径。总指挥第一条发布查询 `task-519689a7-c1da-4e6c-bcca-4c44788ebde8` 的唯一 Run 为 uncertain。正式 recover 显示原 thread idle、队列零、无待解除的 unresolved。该 Run 的整数秒区间中，上游 app-server 接收日志未见 turn/start、thread/queue/add 或 turn/steer，独立 Task 运行时状态文件没有生成。原账本和首败均保留。[独立 Pay 成功与总指挥首败](release-queries.json)
- 正式 Run 的冻结网络策略与 G39 已应用策略逐字段比较，只有本机继承基准 `inherit_evidence` 不同。该工件的 Codex StartTurn 以整个结构进行严格比较，在向上游提交 turn 之前拒绝。这一轮现场门禁已验证接单状态，真实总指挥查询未通过。
- [私有原始文件哈希](raw-sha256.json)仅引用本批来源。仓库文件可由 `sha256sum -c SHA256SUMS` 复核。
