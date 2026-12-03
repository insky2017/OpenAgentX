# oaxops 最小 systemd 代理修复（2026-12-03）

## 本轮结果

- `oaxops` 的前台与事件 Codex 子进程优先保留既有代理及绕行设置；最小环境缺少代理时，只读取本机 Mihomo 顶层 `mixed-port` 并使用回环代理。不加载 shell、不修改全局 manager 环境、不在 argv 或回执中保存代理值。
- `send` 使用私有临时 EnvironmentFile 传入调用方显式代理，启动后删除；真实 systemd 验证保留引号、反斜线、美元及反引号组成的合成值。显式空代理和不同大小写 no_proxy 值保持。
- 原子安装 SHA-256 `949e64804471ea1b042d4e4bea67e49925eaf2a84aa68df04763fc9fd43fe8a2`；原独立 thread `01a115e8-e528-75f3-9e30-612d617cfb84` 保持。

## 真实验收与证据

- 最小调用方环境无 proxy，真实 `oaxops send --maintenance` 新 key `oaxops-proxy-273b8b6af6b1` 由 user-systemd 启动；Codex 0.173.0、`gpt-6-astra/high` 在同一独立 thread 完成限定脚本，写入唯一随机标记证明，并在最终答复返回同一标记。receipt 为 completed/exit 0/turn_completed，proxy_source 为 mihomo-mixed-port。[实机验收](evidence/verification.json)
- 真实 systemd EnvironmentFile 往返及配置优先级通过。[环境验证](evidence/environment-checks.json)；首次夹具缺少 `--pipe`，子输出仅入 journal 导致断言失败，修正输出通道后复验通过，未重复模型事件。
- 正式安装后同 key、同正文只返回原回执，全部事件文件哈希未变、没有第二次模型 turn，临时代理文件已删除。[安装后验证](evidence/installed-receipt-replay.json)
- 既有真实跨进程锁、回执幂等及 user-systemd 三项验证通过。[输出](evidence/existing-tests.txt)
- 私有原始材料：`~/.local/state/openagentx/validation/2026-12-03-oaxops-proxy/` 与 `~/.local/state/oaxops/events/oaxops-proxy-273b8b6af6b1/`。Git 仅保存不含网络或账户秘密的效果与哈希。

## 边界与未决项

- 上批 `oax-native-self-20261203-01a23784` uncertain 回执哈希保持；没有重放旧维护事件。
- 本批未停止或重开 OpenAgentX 原 `%83`，未切换 daemon/业务 Worker。schema v7 全域切换和操作者自收尾另有固定工件、现场门禁及最终回执，不由本项代理验收代替。
- completed 证明此次真实维护标记流程完成，不代表未来维护脚本或其他业务效果自动通过。
