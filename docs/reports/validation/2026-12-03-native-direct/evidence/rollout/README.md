# 正式逐域滚动现场

2026-12-03 01:10:09 和 01:11:54（UTC+8）分别从正式系统采样。两次相隔 105 秒，目标 Worker、原 thread 的独占 writer、原 pane 与客户端 PID 逐项一致。已安装 CLI 的 SHA-256 为 `15e651355fc8ce970f655aa5e5540781b549ca3944d3b4696a9b7fd0c785e534`。

| 领域 | Worker generation | 终态 Worker PID / writer PID | 窗口、pane 和恢复方式 | 原 Task / Run |
|---|---|---|---|---|
| identity-service | 23 → 24 | 4083747 / 4083852 | @30/%103 直连；原窗口名 identity 调整为 identity-service，%170 原进程保留 | 6 / 6 |
| oneaxe-voice | 23 → 24 | 4107566 / 4107693 | @52/%172 直连；原窗口名 oneaxe voice 经绑定改为 oneaxe-voice，%173 原进程保留 | 40 / 40 |
| rhythm | 21 → 22 | 4124674 / 4124797 | @28/%164 直连，原名 rhythm | 14 / 14 |
| pay-service | 23 → 24 → 25 | 50947 / 4023969 | @27/%154 恢复为官方客户端连接原共享宿主，原名 pay-service，直连回退 | 5 / 5 |
| orchestrator | 36 → 37 | 4142509 / 4142667 | 原无专属 pane，G37 继续持有 G36 最近成功 Run 绑定的 thread | 3 / 2 |

原始 Task/Run 核对项包括目标集合、ID、状态及版本。两次采样都重新查询账户正式账本，并校验每个目标的原 thread 及真实 writer。三个直连前台还有同端点、原 cwd、官方 Codex 子进程和 `terminal.lock` 的内核持锁 PID。daemon 在 schema 6 继续使用原 PID 989491。操作者的 OpenAgentX Worker PID 998271、前台和共享 writer 4023969 保持，Quote Worker 离线。正式现场没有发送业务请求。

## 失败与恢复

- Identity 的首次精确归档超时。按同一 ID 读回 archived_sessions、notLoaded、writer 已释放后续办 unarchive，只归档一次。第一次重开前台退出 1，核对该窗口旧名与既有 managed 标记后，只将 @30 恢复为其领域名，再在原 %103 重开。
- Voice 首次只读预检报操作者归属变化。实际共享 writer、原 thread 和 Worker InvocationID 再核对一致，正式 stop 从原状态执行一次。
- Pay 在候选 G24 的首个短时采样中已取得原 pane 和锁。跨域补采发现该前台退出。两次直连和一次显式旧桥接均退出 1。官方 app-server 在三个失败时间窗各收到一次 `account/read`，还未走到 `thread/resume`。Pay 的 `account/read(refreshToken=false)` 在 15 秒后返回 RPC -32603 和 timed out，Rhythm 同时返回账户。
- 随后在同一私有临时目录以相同的 Codex 0.173.0、账户和配置文件启动两次独立 stdio app-server。每次只初始化并请求一次 `account/read(refreshToken=false)`。沿用 Pay 登记网络时 15.03 秒返回 RPC 错误，唯一调整为原终端的回环代理变量后 1.14 秒返回账户。两次没有创建 thread 或 turn，原登录文件与配置按字节复核一致。这项对照定位到读取账户的网络路径，支付域的源码问答未在此复验。[隔离账户读取](account-network-comparison.json)
- Pay 定向回退至原 Worker SHA `ba9f0b6fe25490afbfc76f99e704e05c1d85a18b80d21d9040e4102e1e4edce1`。普通 resume 55 秒后原 thread 仍为 notLoaded，前台遂在同一 %154 通过官方 Codex 显式连接原共享宿主后恢复。G25 原版 backend 对该 thread 为 notLoaded，原共享宿主对同一 thread 为 idle，队列与后台终端均为零。仅 Pay 的用户级持久实例 drop-in 固定已验 SHA，运行时临时覆盖已清除。user manager 重读配置前后 InvocationID、PID 和 generation 相同，登记 env 文件为零字节。当前采用磁盘持久配置与生效的 ExecStart 读回验证，未重启宿主。

## 复核

- [操作回执](operations.json)记录正式 stop 的命令 ID、代际及应用次数、归档/还原状态、原生前台归属、失败与 Pay 回退。总指挥的输入锚点保留 G36 最近成功 Run 及 active binding 的同一 thread，早期 G35 只用于区分盘点时点。
- [双采样](samples.json)记录两个时间点的进程镜像、Worker 租约和健康、app-server 对端、内核独占 writer、tmux 元数据、历史集合核对及保护域。持久字段 restored_unconfirmed 是重启载入的旧运行快照；实际可接单及前台状态按正式 Worker 登记和实时原生协议分别复核。
- [原始文件 SHA-256](raw-sha256.json)从私有目录 `~/.local/state/openagentx/validation/2026-12-03-native-orchestrator/run-qx6y_wtc/rollout` 中按文件名白名单提取。本目录可执行 `sha256sum -c SHA256SUMS`。在私有原始目录，可将清单的每个 sha256 值与对应相对路径的 `sha256sum` 比较。数据投影只包含状态、标识、计时、哈希和进程归属。
