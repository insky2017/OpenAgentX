# Guardian 原会话消息投递修复

- 结果：已修复并原子安装 `oaxops`，原 Guardian thread 已收到一次真实只读确认并正常答复。仅更新独立维护入口与使用文档，没有部署本仓 Go 候选、重启正式 daemon/Worker 或操作原生前台。
- 源码基线：`e53f73a8cea8eb6364baa1fdd39e5853d4fa69f7`。产品改动限 `scripts/operations/oaxops`；配套测试、隔离脚本、使用文档及本记录。安装文件与隔离验证源码 SHA-256 均为 `e122fe9393e800773386ba141430100e88793fa88c524b0a273148cc9b926fab`。
- 原始证据：`~/.local/state/openagentx/validation/2026-12-04-oaxops-native-event/`。本目录仅保留结构化摘要与校验清单。

## 根因与行为

旧入口只探测 oaxops 自有 `writer.lock`，未检查 Codex 原生 writer；`event` 又启动独立 `codex exec resume`。因此前台/共享服务器已经持有原 thread 时，自有锁空闲仍会遭遇 `already has an active writer`。这不是重启全部 OAX 服务可以解决的消息投递方式问题。

新入口连接 `${CODEX_HOME:-$HOME/.codex}/app-server-control/app-server-control.sock`，核验登记 thread 与工作区，订阅原会话，通过 `thread/queue/add` 投递一次消息。忙时由官方队列在当前轮结束后另起一轮；不调用 `turn/start` 合并输入，不另启 app-server，不删除或夺取锁。`open` 直连同一服务器，前台不再占用维护事件锁。

`status` 区分 `event_busy`、`native_writer_busy`、`thread_status` 与 `can_send`。原生 writer 在同一服务器内可以正常接收消息；其他服务器持锁、身份不符或探测失败均拒绝发送。事件按消息 ID、正文、独立 turn ID 和非空最终答复核验完成，断连或回执异常保留 `uncertain`，不自动重发。

## 验收

| 层次 | 结果与边界 |
| --- | --- |
| Unix WebSocket / 文件锁集成 | `python3 tests/operations/test_oaxops.py`：8 项通过；覆盖同服务器原生持锁、其他服务器持锁、身份不符、无服务器、原回执复用、丢 ack/错 ack/其他 turn/空答复不误报及不重放。记录 `tests01.log`。 |
| 真实隔离 Runtime / PTY | `python3 scripts/validation/oaxops_native_event_e2e.py --out <新目录>`：`e2e03` 通过；真实 Codex 0.174.0、官方前台、工具、Unix socket 与 user systemd，仅 Responses 上游替换为确定性本机夹具。两个不同最终答复均在持续打开的 PTY 出现；忙轮后独立执行，重复事件不增加 turn，前台/server PID 与原生锁 inode 保持。 |
| 正式原 thread 只读确认 | `oax-native-check-20261205-15da2b9a9a78`：`completed`，exit 0。thread `01a115e8-e528-75f3-9e30-612d617cfb84`；turn `01a241d9-440c-7f31-8c4b-eb68f3f5ae10`；最终答复精确匹配确认标记。原始 rollout 核验该轮工具调用为 0，实际模型 `gpt-6.2-astra`、推理强度 `xhigh`、工作区 `/home/sky/docs`，证明未被旧登记模型覆盖。 |
| 正式环境保护 | daemon、六个在线 Worker、旧 ask socket 的 PID/InvocationID/状态均保持；Quote 继续离线。原 pane/root PID、正式 CLI SHA 保持；旧 `oax-main-e53f73a-cutover-4ef87e78-v1` 全部文件哈希不变，仍为 `uncertain`，未重投。记录 `live-before.json`、`live-after.json`。 |
| 静态门禁 | `git diff --check`、`./scripts/check-legacy-control-paths.sh --release` 通过，冻结 ADR 原文未变。仅 Python 入口变更，未重复 Go/Web 全仓测试。 |

实机确认时 `OAX:3.0 @33/%111` 显示原 zsh；没有替用户重新启动或替换该 pane。因此本机证明到“原 thread 收信并完成”，已打开前台的实时显示由隔离真实 PTY 证明。用户在该窗口运行 `oaxops open` 可回到原会话查看记录。

## 首次失败与验证限制

- `probe01`：官方 `codex exec resume --remote` 对新历史模式返回 `list_turns is not supported yet`，exit 1，未被当作可用方案；同次 proxy 探针阻塞后只中断自有探针进程，记录保留。转为官方队列 RPC 后 `probe02` 与完整 E2E 通过。
- `e2e01` 已通过。补强两个不同答复的 PTY 观察时，`e2e02` 的 `fact.txt` 内容不符合既有模型夹具的黄金断言，工具返回 `uncertain`；修正隔离文件为 `FACT=RESIDENT_INQUIRY_OK`，新夹具 `e2e03` 完整通过，未重放旧测试事件或正式任务。
- 实测版本限 Codex 0.174.0、Python 3.12、websockets 15.0.1；队列协议属于实验能力，未验证旧版兼容。服务器断连后不自动恢复投递；用户手动删除队列项的完成回执未覆盖，需人工查看原队列，不能据此重发。
- 本轮不执行旧部署 handoff。安静长轮不设任意总截止；传输连接/请求设局部超时，断线保留不确定结果。

## 安装与后续维护

安装回执 `installation.json` 保存源/目标 SHA、旧入口备份及原 session 保持结果。`/home/sky/docs/OAXOPS.md` 同步新使用方式并保留其本地 Worker 恢复手册链接，备份为 `OAXOPS.before.md`。使用方法见 [oaxops 指南](../../../operations/oaxops.md)。

若以后需回退独立入口，应先确认没有活动 oaxops 事件，核验本批 `oaxops.before` 哈希后原子恢复；旧入口仍有独立 writer 冲突限制，不得借回退重跑旧不确定事件。正式 OAX 服务上线另行安排。
