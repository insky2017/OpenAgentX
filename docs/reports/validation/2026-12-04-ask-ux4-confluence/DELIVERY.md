# resident ask 与四项 UX 合流交付

- **隔离集成验收通过；未部署。** ask 独立提交 `060569a0082550d759769530dade0c22cf2941d2`，与 `ux4/integration` 的 `3cc792005cecfc0302d87f1c45463ca3c331efb7` 合流。产品整合提交 **`a366f2df1510175ad978d009007a2bfa3f6d6e4c`**，Git tree `849094bf498c69fbc6af2e7679430c7ea8ff11d0`，无合并冲突；自动合并的 Worker client 与 RunManager 已复核，保留租约门禁、传输分类及精确撤单处置。
- 四线 Worker → Native → Web → Console 的独立提交、合并顺序及术语表 `5b42ab9` 历史全部保留。详见[四项 UX 原交付](../2026-12-04-four-ux/DELIVERY.md)与[ask 独立交付](ask/DELIVERY.md)。分支 `integrate/ask-ux4-20261204`，工作树 `/home/sky/work/touzi/OneAxe/steadyflow/OpenAgentX-ux4/confluence`。
- 主现场原在途 ask 内容已独立纳入提交；开始时无暂存改动。快照、完整补丁、原 index 和未跟踪文件备份均保留，未 stash/reset/clean。正式八个服务记录、七个 thread 与 65 个 pane 前后完全一致；九份冻结 ADR 原文件哈希不变。未向正式领域派测试任务，未修改其他仓库、安装件、配置或单元。

## 最终工件与全量门禁

- 候选 `/home/sky/.local/state/openagentx/validation/2026-12-04-ask-ux4-confluence/candidate01`，**SHA-256 `9a8994b0e3111595a0f3d3aa993c6aef5a1cc46a2882c6430b5e45f10b8096f3`**。由完整整合源码 `go build -trimpath -buildvcs=false` 生成；207 项真实编译输入及工具版本见 `build-manifest.json`。最终交付报告提交仅改变文档，不改变产品源码或依赖树。
- 静态产物为本隔离工作树 `web/dist/`，8 件 SHA 见 `web-assets.json`；未同步正式静态目录。
- 原始证据根目录 `/home/sky/.local/state/openagentx/validation/2026-12-04-ask-ux4-confluence`。下列命令、退出码、耗时与日志哈希逐项记录于 [summary.json](summary.json)。

| 验收 | 实际结果 |
| --- | --- |
| `go test -count=1 -json ./...` | 退出 0，72.766 秒；40 个含测试包通过，1506 个测试/子测试 PASS，6 个无测试包。未使用 `-skip` 或 `-run` 筛选。原有 6 个 opt-in 测试因未显式启用按原规则跳过，名称及原因列于摘要，不计为通过。 |
| 原 Console 失败及本机生命周期 | `TestIsolatedDefaultProfileWorkflowShowsTaskProgressAndKeepsWorkerResident` 31.22 秒通过；`TestLocalPeerDailyCLIAndConsoleWorkflow` 32.02 秒通过。本轮实际运行后者，没有沿用上批主动排除。 |
| ask/Worker/Native 定向交互 | 全仓包含在线/离线准入、1/2/3 层祖先 409、空会话表、queued/starting CAS、claim 后撤单仍常驻、短断恢复/失租/不重放，以及绑定补偿、并发身份、termios 与既有窗口导航测试。独立修正的五包 21 顶层测试另通过 `-race`，四项旧行为负控均预期失败。 |
| `go vet ./...` | 退出 0。 |
| `./scripts/check-legacy-control-paths.sh --release` | 退出 0。 |
| `npm --prefix web test` / `npm --prefix web run build` | 均退出 0，23 项前端测试与 PWA 检查通过，构建成功。 |
| 最终 built UI / 真实 Chromium | 36 项通过；Chromium 153.0.8010.12，手机 412×915 触控及桌面 1280×900。caller 仅总指挥可发/补充/追问，管理写入口隐藏；其他角色权限、草稿、离线禁写、SSE 重连均保留，控制台无渲染异常。两张移动截图已复核。浏览器上游为 loopback API 夹具，不混称真实 daemon 的浏览器验收。 |
| 最终候选 / 真实 HTTPS daemon + oaxctl | 77 项通过，schema v7；caller 目标限制/管理写 403、禁用后旧 Cookie 401、owner 原会话保持。隔离 daemon 正常退出。 |
| 最终候选 / Native 真 PTY 与 tmux | 13.357 秒通过。tmux 内外 Bash 与受管根登录 shell 的完整 termios 恢复；exec 失败补偿；唯一既有窗口导航保持两原 pane PID；resume --native 调用真实 raw-mode 子进程，异常退出 17 后返回可用 shell。控制/RPC 为隔离夹具，4 次 thread/read，控制 HTTP 全 GET。 |
| 最终候选 / 常驻 ask 完整路径 | `integrated01` 全新目录与任务，120.088 秒退出 0。CLI、daemon、两个常驻 Worker、官方 Codex app-server、真实工具和原生 TUI 全部执行；仅 Responses 模型上游是确定性 loopback 服务。无公网模型凭据、无旧任务重放。 |

## 合流工件的关键 Task / Run 证据

- **忙时排队**：stderr 实显“目标正忙，排队等待中”，API 逐步观察 queued→running→succeeded。Task `task-69d12145-8e06-48c4-a70e-f4649d8d7cb5`，唯一 Run `run-7468ff98-8956-4723-a07a-833bbb248a6f`，stdout `QUEUE_FINISHED`，零取消事件，TUI 实时显示。详见 `integrated01/evidence/busy-queue.json`、`busy-queue-proof.json`。
- **queued 超时**：本次询问原子取消且零 Run，忙任务继续完成。已 claim 尚未 Begin 的更窄竞态通过真实 Runner→Worker API→SQLite 集成覆盖；不会因此终止 Worker，也不吞掉非法代次/fencing。
- **running 超时不杀**：Task `task-2e29227c-fd8d-4b65-8f48-a70da178827e`；CLI 超时非零、stdout 空，stderr 返回同一 task_id。此刻实际 Runtime 在原 thread `01a2416c-edf5-7940-9a69-a7e67ef9705b`、turn `01a2416d-5b91-7051-9992-90a1c57bd3e1` 执行。Run `run-601d7d30-0e0d-4186-976a-4417aed84777` 之后 succeeded，结果 `RUNNING_FINISHED` 可读且显示于原 TUI；取消事件为 0、没有第二个 Run。账本快照 Run 字段仍为 starting，Runtime running 证据另存于 `runtime-at-timeout.json`，不混同两者。
- **真实工具嵌套**：父 `task-e4b50aa9-b15f-402e-aa5d-e49db9c5723a` → 子 `task-1ff554b2-5dab-46b3-8e99-d5b32bd63e24`，实际 shell 内调用普通 CLI，父链自动关联且双方 succeeded；`nested-chain.json` 与各 Task/Runtime 快照可核对。
- `agent_sessions` 始终 0 行，正常问答实际读取 `fact.txt` 并使用原 thread 连续性标记；两工作区事实文件未改，两 Worker 最后仍 online。未知目标、自问失败且 stdout 空、没有新增任务。

## 失败记录、边界与交付顺序

- 上批旧候选的 HTTP 429 和 uncertain 记录完整保留，不拿其结果替代本工件。此次第一次模型夹具未识别 Codex 新 `additional_tools`，如实失败；修好真实协议后再用新目录验证。四项交互审查的旧行为负控、第一次夹具缺参数/`requested_by` 均单独留档；没有降低断言、以超时算成功或重放旧工作。合流后指定全仓门禁首轮均通过。
- 6 个原有 opt-in 分别涉及生产形态 native probe、inherit 实机探针、两项外部真实模型、AGY help、独立 Web session browser harness。本轮另行执行的官方 Codex+确定性模型、真实浏览器和真实 HTTPS 验收边界如上；不宣称测试了未启用项目、公网模型质量或正式在途 Run/五个前台跨重启无损。
- 询问只读是软提示词；它使用目标常驻会话。Worker 恢复只涵盖可证明未发送的连接故障和只读请求错误，已发送写操作丢回执仍 fail closed。不能据此承诺任意 daemon 重启均保持 Worker 进程。
- 全部自建 daemon/Worker/app-server 已回收，模型认证副本不存在；浏览器、PTY、临时 tmux 夹具按自有生命周期退出。`fixture-cleanup.json`、`production-comparison.json` 可复查。
- 本报告之后只新增文档提交，再以已验提交快进 main、执行 `git push origin main` 并实读远端。最终 Git 回执保存在本机 `git-delivery.json`，交付答复给出最终完整 SHA。源码已验与正式上线分开：后续经用户代码审核，再交 Guardian 按[方案](../../../plans/2026-12-04-resident-ask.md)排空、备份、统一切换 CLI/daemon/Worker、保留原 thread/pane 并受控退役旧旁路；本轮不执行。
