# W1：既有 Web 的私有祖先权限边界

- 实现提交 `51fa2de90586bb266452f6ce63a2a64caa7bc65b`。根代理在正式纯只读 candidate04 check 首次发现旧 Web 0775目录/0664文件被拒；这些当前UID节点处于已验证0700安装家目录下。正式权限、文件、服务均未修改；本报告不冒称正式 check 已通过。
- 新增仅既有 Web 使用的校验器：完整父链安全且已有当前UID0700祖先时，允许当前UID组可写叶；world-writable、symlink、外部owner、未受保护祖先仍拒绝。放宽的可写普通文件必须单硬链接，避免从其他路径写同一inode。通用 secure/RequirePrivate、候选包、binary、凭据与快照验证不放宽。
- preflight、备份源、Web交换目标使用该窄入口。备份保留symlink形状供拒绝，只对新副本核类型/owner并收紧目录0700、文件0600，然后以通用私有校验验证；源权限保持。旧 Web 根0775不再使实际切换/恢复阶段重新阻断。
- 10项定向首轮9通过、1失败：夹具为模拟0750外层而误使 Runtime socket 父目录非私有，严格Runtime检查正确拒绝；当时Web与实际HTTP验证已通过。将实际socket移入独立0700夹具目录后，仅该失败用例复验通过（12.84秒）。原始失败和后续复验分文件保存，产品权限规则未因夹具失败而继续放宽。
- 隔离证据覆盖0750外层→0700安装家目录→0775 Web/assets与0664资源的纯check，检查前后全部夹具文件mtime/mode/size不变；backup源不变、新快照严格私有；web-only及rollback恢复原文件SHA且零服务动作；candidate与binary组写仍拒绝。symlink、硬链接、缺屏障和world-write用真实临时文件；foreign owner仅替换lstat的UID元数据，未用提权chown或修改宿主所有权。

证据目录 `/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w1/existing-web-permissions-fix`，清单仅纳入本报告和本次静态记录。最终文件共37项用例，未宣称最终全矩阵通过。V另发现的坏候选恢复短窗口与本次Web权限问题分开调查，不能以本修复代替该门禁。

## 下一步

- 根代理合流，待candidate05一次正式纯只读check复验。
- W1独立处理坏候选恢复等待窗口；V保留既有现场并据新候选完成剩余门禁。
