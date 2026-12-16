# 领域负责人快速接入与 Codex 会话交接

日常只需记住三步：登记职责 → 启用后台 → 打开终端。后台 Worker 持续接单，模型每轮结束后可以空闲；终端关闭不会关闭 Worker。网页工作台为 [本机入口](http://127.0.0.1:18100)，能观察正式 Task、Run、消息与结果。

## 安装一次，再给 Agent 一句指令

从 OpenAgentX 工程运行以下命令，建立指向仓库单一来源的用户级软链：

```sh
python3 scripts/oax-skill.py install --scope user --all-hosts
python3 scripts/oax-skill.py check --project /absolute/project
```

`--all-hosts` 还会建立 `~/.local/bin/oax-join`、`~/.claude/skills/oax-join`、`~/.gemini/config/skills/oax-join` 三个链接。确保本机用户和总指挥运行环境的 PATH 包含 `~/.local/bin`，并已安装 `openagentx`。Claude Code 与 AGY 输入 `/oax-join` 查看技能。它们都可以发起草案，后台则可选择 Codex 或 AGY。已有会话的完整交接只支持 Codex。

省略 `--all-hosts` 只安装标准短名 `~/.agents/skills/oax-join` 和兼容长名 `~/.agents/skills/openagentx-join`；仅供某个工程使用时，改用 `install --scope project --project /absolute/project`，写入该工程的 `.agents/skills/`。通常选择一种安装范围。安装器先检查两个入口，不覆盖已有不同目录或链接；重复安装同一来源保持不变。已有指向同一工程的长名链接保留，只补齐短名链接；不同来源的旧链接会报冲突，需要先核对，安装器不替换它。移动或删除来源仓库会使软链失效，届时自检会明确失败。

`install` 只证明链接已建立；`check` 会启动独立、短生命周期的 Codex app-server，通过真实 `skills/list` 分别核对两个名称、对应源码路径和 enabled，既不创建 thread/turn，也不调用模型。它不保证已经运行中的对话立即读入 Skill；在目标 Codex 用 `/skills` 或 `$` 查看并选择 `oax-join`（旧名称 `openagentx-join` 仍可使用），必要时按宿主提示刷新。不要为了刷新技能中断正在托管的任务。

最短调用只需单独输入：

```text
$oax-join
```

技能会利用当前工作区、工程说明和对话拟定配置，只请用户解决无法推断的歧义。也可以直接说「让当前项目成为 OAX 领域负责人，新建独立会话」。长名 `$openagentx-join` 同样可用。

## 一份草案，两种入口

- 本机对话使用当前工程根目录，调用 `oax-join draft --here`。模型从标准输入提供[接入数据](../../skills/oax-join/SKILL.md)，无需将文件写入工程。
- [从 Gemini 发起](mcp.md#在-gemini-中使用)时，指定总指挥查找项目。总指挥通过 `oax-join discover 项目名 别名` 在登记工作区的直接子目录中匹配名称、README.md 和 AGENTS.md。只看普通说明文件的开头，不跟随软链，不读 tmux 画面或历史；pane 数只作辅助信息。总指挥结合说明整理职责，用 `oax-join draft --project 项目名` 落下私有草案。远程不指定本机路径，也不交接任何旧 thread。工作区之外的项目请从本机项目目录发起。
- 两者均返回 `pending_confirmation` 和编号。请在本机终端运行下列命令，将 CODE 换为实际编号。第一行仅查阅，第二行确认该版本并执行。也可由本机交互会话展示配置，收到本人确认后执行第二行。

```sh
oax-join show CODE
oax-join confirm CODE
```

草案位于 Worker 配置目录下的 `onboarding/`，编号绑定职责、目录和当前 profile。内容或目录变化须重新拟定。草案编号仅供核对，草案确认由本机 owner 完成。该命令提供误操作保护，同一操作系统用户下的程序仍共享该用户权限。仅在信任的本机环境使用。隔离 profile 用 `oax-join --profile-home /absolute/profile 子命令`，所有步骤使用同一 profile。

- `history=new` 通过 `agent create --start` 热注册。命令回读实时目录后才返回 `ready=true`。同版本重复确认只核验状态。首条工作消息触发后台会话，不打开 tmux。失败时用 `openagentx agent status ID --json` 核实，已登记但未就绪时检查后台并按需 `openagentx agent resume ID --no-open`。不要重放业务任务。
- `history=current` 仅限本机 Codex。确认草案后，原线程和交接摘要保存在本机，阶段为 `local_prepared`。请沿用原回执，已有确认不必重做。后台接管还需本人确认一次。

## 保留原会话并启用后台

先在原会话完成本轮工作和待审批事项。以下入口任选其一。不要在对话或任务里发送密码。

### 在指挥台确认

1. 用**初始管理员**登录，打开 **待办 → 负责人接入**。这里只列出本机已确认并准备好的 Codex 原会话。找不到时先核对登录账号、主机版本和本机回执。忘记密码请按[本机恢复说明](../../README.md#忘记初始管理员密码)操作。
2. 点击 **检查交接条件**，核对职责、工作区末级目录、草案编号和原会话尾号。共享后台须核实同一个写者且原会话空闲。独立后台须先释放原写锁。主机缺少合规的用户服务模板时，请先在本机处理。
3. 点击 **确认交接并启动**。预检有效期 5 分钟，仅供本次登录使用。登录已满 5 分钟须再次输入管理员密码，自动续期不重计登录时间。断线后先刷新并核对状态，页面不会自动提交。
4. 看到 **可开始工作** 后进入频道。若显示 **已登记，待核验**，核对原会话、网络与后台状态，刷新列表后用同一条回执重新预检。无需重建负责人。交接本身不会派发任务。

### 在独立终端确认

以下命令以 `research` 为例。隔离 profile 请使用回执中的完整命令和同一 `CODEX_HOME`。原会话交接使用同 UID 的本机 owner 通道。

```sh
openagentx agent list --include-pending --json
openagentx agent status research --json
openagentx agent handoff research --check --json
```

只有本机 owner 能在目录中额外查看待接入项。默认目录、MCP、自动路由只使用正式身份。草案和本机准备回执都不代表已经接单。

| `state` | 含义 | 怎么做 |
| --- | --- | --- |
| `pending_confirmation` | 草案待确认 | 用 `oax-join show CODE` 查看本机版本 |
| `local_prepared` | 已准备，尚未登记 | 先看交接预检，解决 `blocking_reason` |
| `registered` | 已登记，后台交接或启动尚未核实 | 查状态、预检及该后台的用户服务，保留同一 ID |
| `ready` | 当前后台已就绪 | 查看 `can_start_now` 判断是否需要排队 |
| `blocked` | 本机准备资料不一致 | 核对原资料和 profile，保留原线程 |

`handoff --check` 只读核对原草案、目录身份、职责、Worker 配置、实际用户服务、控制中枢中的会话归属以及 Codex 原生写锁。检查不会生成新线程或发起模型工作。检查失败时退出非零，JSON 仍给出原因和下一步。控制中枢未初始化时，离线回执只能说明本地已准备，`registered=null` 表示登记状态未知。

- 看到“原会话已关联其他负责人”，先核对已登记的会话归属，勿重复接入。若提示“无法核实本机后台的会话记录”，在主机运行上面的预检定位相关目录，检查记录及权限，勿自行删除状态或锁。其他后台已关闭、能确定属于不同会话的历史记录不会阻挡交接。
- 提示工作区不一致时，核对原目录是否移动或被替换。提示交接资料不一致时，核对原草案、职责与回执。问题解决后在指挥台点 **重新预检**，通过后仍须本人确认。
- 看到 `thread_status=active`，先在原窗口完成工作和待审批事项。停止一轮工作不会自动释放写锁。
- 看到 `worker_target=shared_daemon`、`host=managed_daemon`、`thread_status=idle`、`writer=same_daemon` 时，前后台可在本人授权后使用同一个 App Server、同一线程和同一原生写者。仅凭空闲状态不能接管。
- 独立后台需要核实原会话已持久化、写锁已释放。请在关联的官方客户端中退出该会话，CLI 可用 `/quit`，再复查。若共享后台仍持锁或证据不全，请保留原状。不要删除锁文件、归档会话、关闭其他线程或重启共享进程。

只有预检退出 0 且 `handoff.can_handoff=true` 时，才由本人继续。

```sh
openagentx agent resume research --no-open
openagentx agent status research --json
```

核对终端显示的原线程、工作区和使用方式，输入终端显示的确认短语。首次登记还会在原管理入口验证 owner 密码。交接条件有变化将停止。若登记已完成而后台启动失败，先查看 `journalctl --user -u openagentx-worker@research.service` 和 `status`，核对网络与原线程后重新预检，再用同一 `resume` 继续。不要重复建档或重放业务任务。

`registered=true` 表示正式目录已有身份。只有 `ready=true` 才报告后台就绪，`can_start_now=true` 表示可以立即开始。后台验收会核对当前代际、网络、原线程和宿主写锁，再持久启用 Fleet。就绪后可用 `openagentx agent open research --native` 打开原生窗口。

## 仅离线准备

若希望先收集交接资料而不启动服务，可以这样说：

> 使用 `$oax-join`，将当前工作准备为长期领域 Agent。稳定名字为 research，职责是本工程研究与实现，需要向 pay-domain 咨询支付接口；工作目录沿用当前目录。保留当前会话历史，整理已完成、下一步及未知副作用，只完成准备并报告回执。

Skill 会根据已有上下文收集四项资料：**稳定名字、工作目录、职责、协作对象**。显示名可默认同稳定 ID；协作对象用明确的空列表表示暂不协作。模型写一份私密 JSON，再调用随 Skill 提供的 helper：

```sh
python3 ~/.agents/skills/oax-join/scripts/prepare.py --inspect
python3 ~/.agents/skills/oax-join/scripts/prepare.py --example
python3 ~/.agents/skills/oax-join/scripts/prepare.py --brief /private/join-brief.json
```

helper 从 `CODEX_THREAD_ID` / `CODEX_SESSION_ID` 自动捕获当前 ID，或接受 brief 中明确提供的 ID；所有来源必须一致。未获得可信 ID 时默认失败，不扫描“最新会话”，也不静默放弃历史。用户明确选择 `history: "summary"` 时才只交接摘要。资料格式见[brief 格式与流程](../../skills/oax-join/SKILL.md)。

它在 OAX 私密目录生成标准 ROLE、HANDOFF、资料来源及原 CLI 回执，复用已安装的 `agent join --prepare`；不写业务工作树。协作对象只是接入意向，不授予通信权限。重复相同输入复用资料；冲突不覆盖。若要隔离验证，可传 `--profile-home /absolute/isolated-profile`，生成的后续 status/resume/open 命令也保留同一 profile。

准备成功必须为 `local_prepared / ready=false`。启用和原线程归属按上面的交接流程核验。日常同步 `openagentx ask` 不需要配置职责目录或双方 peers；这些许可只用于原有异步协作，见[托管协作指南](managed-collaboration.md)。当前会话若已经托管，应先查看自身状态，不能用 join 接管自己。

## 没有安装 Skill 时

> 请先运行 `openagentx agent join --help`。将当前目录与我们约定的职责登记为长期领域 Agent，使用稳定名称；保存简短交接说明，并以 `--prepare` 完成自初始化。只有能够明确获得当前 Codex thread ID 时才传 `--thread-id`，不要猜测。完成本轮后告诉我登记结果以及 resume/open 命令，由我在本轮结束后启用。

这条指令可直接使用，不要求安装 Skill；也可让 Agent 读取本仓库 `skills/oax-join/SKILL.md`。没有明确 thread ID 时，可以明确选择职责与摘要交接，但不能声称完整原生历史已迁入。已知 ID 时，先在独立本机终端核对原线程的宿主和写锁。

## 新建与迁入

`agent add` 默认继续使用 AGY。新建 Codex Agent：

```sh
openagentx agent add --runtime codex --id research --name Research \
  --workspace /absolute/project --role /absolute/project/ROLE.md
```

已有 CLI 在当前轮准备交接时，先看 `openagentx agent join --help`，再执行：

```sh
openagentx agent join --id research --name Research \
  --workspace /absolute/project --role /absolute/project/ROLE.md \
  --handoff-file /absolute/project/HANDOFF.md --prepare
```

`join` 默认 `--runtime codex --prepare=true`，只创建本地身份、Worker 配置、私密环境和准备回执，Fleet 条目禁用。它不会启动 Control 或 Worker，也不会注册数据库身份、领取任务或声称已绑定运行中的 CLI。角色和交接文件保存私密快照；相同输入可重复执行，冲突拒绝。

已知原线程 ID 时可明确传 `--thread-id`；已知受管 app-server 地址时可传 `--endpoint`。不自动猜测 Desktop 会话。线程的首次交接及后续续接仍由运行时与 Task 账本决定，准备回执不是 live readiness。

未指定原线程时，当前轮结束后由用户激活。指定原线程时先按上面的流程预检和确认。

```sh
openagentx agent resume research
openagentx agent status research
openagentx agent open research --native
```

首次 resume 会按现有管理入口注册身份，可能需要本地 owner 密码；可用 `--password-file` 指向私密文件。成功登记后保留输入指纹，后续 resume 不重复注册。只有 Worker、网络和 readiness 全部通过后，才持久启用该 Agent 的 Fleet 条目，供后续批量启动；失败保留禁用状态。当前 CLI 不应在仍执行自己的 turn 时调用 resume 来接管自己。

`--native` 在核实本机 owner、Worker 私有 socket 和原 thread 后，打开官方 Codex 终端。新登记的专家可由首项正式任务建立 thread；一键创建时显式使用 `agent create --open`，则经正式权限与会话发布校验创建空 thread，不启动模型轮次或业务任务。需要状态面板时使用 `--console`。前台输入由官方 Codex 处理；后台派单继续使用 OAX Task/Run。

本机 owner 具备 `console.control`、目标配置为本机受管 Codex，且当前为交互终端时，`agent open <id>` 默认采用上述原生入口；脚本、非 owner 及非 Codex 保留原行为。`--web` 显式打开或输出指挥台链接，与 `--native`、`--console`、`--no-open` 互斥。原生入口先核验配置、权限、Worker 和 endpoint：目标窗口缺失时仅创建该 Agent 的窗口，已有原生窗口则核验身份后切入；不会覆盖其他窗口或分屏。在目标窗口 pane 0 启动则原地绑定，不递归建窗。`agent resume <id> --native` 使用相同打开规则。

版本边界：上述交互式默认原生入口、缺窗创建及 `--web` 属于 `be63f6c` 候选，截至 2026-12-06 隔离验收尚未部署；已安装 `a366f2d` 的使用者仍显式选择 `--native`，不依赖新候选的自动建窗行为。实际安装及本批验证见[发布流水](../reports/RELEASE-HISTORY.md)和[候选交付](../reports/validation/2026-12-06-engineering-ux/DELIVERY.md)。

新 Codex Agent 的代理优先保留既有私密 `<worker-dir>/<id>.env`；也可显式导入 `--environment-file`。无既有文件或显式来源时，从用户 `~/.config/mihomo/config.yaml` 的 `mixed-port` 读取本机代理端口并持久保存；不猜测固定端口。`NO_PROXY/no_proxy` 包含回环地址，保存 `CODEX_HOME` 和已提供的最小 OpenAI provider 环境，不修改全局 Codex 配置。

标准说明位于 `skills/oax-join/SKILL.md`，`skills/openagentx-join/SKILL.md` 为薄兼容入口。在线入口 `onboard.py` 与离线入口 `prepare.py` 位于 `skills/openagentx-join/scripts/`，短名 `scripts` 通过仓库内相对软链共用，已有外部脚本调用仍兼容。两个 Skill 通过本页安装器显式链接到 Codex 发现目录，不会随普通 `agent join` 隐式安装。常驻监听由宿主承担，模型无需每轮 poll。

## 在受管终端切换模型

在官方 Codex 终端使用 `/model`。后台 Worker 订阅当前 thread 的 `thread/settings/updated`，将收到的模型和推理强度保存到该 Agent 的执行偏好。工作台的 Run 记录可核对某次派单实际采用的设置。

在 Fleet 创建的受管 pane 里输入 `/quit` 后，可在该 Agent 的工作目录继续使用 tmux 默认的交互 shell。手动从 shell 启动的 Codex 退出后回到原 shell。再次执行 `openagentx agent open <id> --native` 可打开原会话。

## 故障后恢复接单

Codex 可能先整理历史上下文，再确认本轮输入。此时指挥台会显示进度，Worker 保留原派单并等待确认。无需重发。

若原生窗口已有答复，指挥台仍显示“结果待核对”，先在本机以 owner 身份执行 `openagentx agent recover <id>`。预览会显示原 Task、Run、thread 和恢复条件，不会派单。

- 对共享 Codex 服务，须原进程和原会话仍在，且会话空闲、无排队输入或后台终端。系统按原 Run、完整输入和唯一轮次核验最终答复，不能用窗口里最后一条消息代替。
- 确认预览指向原任务并显示已核实答复后，执行 `openagentx agent recover <id> --confirm`。控制中枢会独立复核并补回答复，指挥台显示“答复已找回”。原异常与 Task、Run 的 `uncertain` 状态保留，实际操作效果需另行核对。已中断或失败的轮次只能恢复后续接单。
- 若无法核实归属或执行仍在进行，保持隔离，勿停止共享服务或删除锁。独立进程仍按原进程、进程组及 writer 释放条件核验。

用 `openagentx agent status <id>` 核对是否可开始工作。若 Worker 已换代且网络尚未就绪，再执行 `openagentx agent resume <id> --no-open` 复核本代网络。需要原生窗口时用 `openagentx agent open <id> --native`。

## 日常观察与边界

- `openagentx agent status <id>` 查看是否可开始、当前任务及最近结果。`openagentx agent open <id> --native` 打开原生 Codex；`--console` 打开 OAX 状态终端。两种界面都不承担后台监听职责。
- 原生输入直接进入 Codex thread；网页、`openagentx dispatch` 和 API 派发的任务有持久 Task/Run。前台忙时，后台输入在 Mailbox 等待空闲。
- 默认代理在创建时保存进 Agent 的私密环境文件。修改代理来源后，已经运行的进程不会自动更新；需要显式调整该 Agent 配置并恢复服务。Codex 当前支持 inherit/direct，命名网络 profile 暂不开放。
- 取消执行时，Worker 会核验工具进程是否已停止。需要重建该 Agent 的专属引擎时，使用 `openagentx agent open <id> --native` 重新打开原会话。需永久驻留的业务服务应独立运行。
- 工具副作用无法核实时保留 `uncertain`。文件 mutation 的 Run 成功而 Task 标记“效果待确认”不代表写文件失败；请结合工作目录中的实际产物验收。取消不会撤销已经写出的文件。

原生直连与故障恢复的实测范围见[最新交付](../reports/validation/2026-12-03-native-direct/DELIVERY.md)。早期工作流的逐项验收见[历史覆盖矩阵](../reports/validation/2026-10-02-codex-workflow/COVERAGE.md)。
