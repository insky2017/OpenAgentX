# OpenAgentX 演进方向：双模 Agent 组织与通信/显示解耦（讨论纪要）

- 日期：2026-12-01（基线 `HEAD`: `66870cf`，待审核方向草案，未改动产品代码与运行服务）
- 关联背景：[用户易用性评估](../reports/assessment/2026-12-01-usability/README.md) · [Orchestrator 初始角色定义](../../agents/orchestrator/ROLE.md)

---

## 一、系统核心定位（北极星目标）

OpenAgentX 的目标不是通用的多租户企业异步工单平台，而是服务于单人核心开发者的**“双模 Agent 组织”**：

> **1 个总指挥（`orchestrator`） + N 个长期驻守各自业务代码库的领域专家（Domain Workers：`rhythm` / `pay-service` / `quote-service` / `oneaxe-voice` / `identity-service` / `openagentx` 等）。**
> - **平时在电脑前**：主力在 `tmux` 终端里直接进入具体领域工位盯细节、做高频交互。
> - **出门在手机端**：通过 Web PWA 或 `oaxctl`，默认找“总指挥”下达高层意图、查看全局进度，必要时对单个正在运行的领域 Agent 随时插话（steer）或叫停（cancel）。

### 两种严格区分的协作关系

以前之所以觉得“总线模式”笨重别扭，是因为把上下级派单和平级问问题揉成了同一套重型异步状态机。接下来按权责拆成完全不同的两类原语：

| 协作类型 | 方向与主体 | 权限边界 | 机制与留痕 |
| --- | --- | --- | --- |
| **1. 纵向“指挥（Command）”** | `用户 / 总指挥 ──▶ 领域 Worker` | **行动级**：允许修改对应仓库代码、运行测试、产出文件 | 总指挥负责解析用户模糊意图、拆解下发、跟踪进度并汇报；**走持久化 `Task / Run` 账本**，供手机端随时查状态、插话、叫停与验收 |
| **2. 横向“询问（Ask）”** | `领域 Worker A ◀──▶ 领域 Worker B` | **严格只读**：仅用于核对接口定义、协议字段、代码事实；**禁止直接要求对方改代码** | **同步 RPC / 工具式一问一答**：A 调一行命令阻塞拿到 B 的回答后在当前轮继续干活；若发现必须改 B 的代码，上报给总指挥或用户，由纵向派单执行 |

---

## 二、外部项目与内部机制对标（Paseo / Orca / Holon / Antigravity）

结合仓库既有的 [Paseo 研究](../reports/assessment/2026-09-23/07-paseo-reference.md)、[Orca 研究](../reports/assessment/2026-09-25/11-orca-reference.md)、[Holon 研究](../reports/assessment/2026-09-26-holon/13-holon-reference.md) 与 Antigravity 自身的协作模式：

| 维度 | Paseo | Orca | Holon | Antigravity（当前助手） | OpenAgentX 取舍 |
| --- | --- | --- | --- | --- | --- |
| **电脑 vs 手机** | 本机 daemon 管会话；手机与桌面是对等客户端，看同一实时流、插话、审批；**不劫持 CLI TUI** | 电脑端主力是纯原生终端；另配手机伴随入口看状态与发指令 | CLI / TUI / Web 连同一 Host，关界面不停后台 | 主会话面向用户，后台任务与子代理实时回推状态 | 复用现有 Web PWA + `oaxctl` 承接手机端，电脑端保留丝滑的 `tmux` 原生 TUI |
| **组织与指挥** | 无指挥者，会话平铺，跨仓靠人肉传话 | 区分普通聊天与受监督编排（Coordinator `worker-start` → `worker_done`） | 强调长期 Domain Agent（固定身份、`ROLE.md`、专属工作区） | 1 个主代理（Coordinator）负责对齐意图、派发子代理与最终把关 | 融合 **Orca 的主从编排** + **Holon 的长期领域身份**，启用 `orchestrator` 作为手机第一入口 |
| **Agent 间沟通** | 无原生跨 Agent 询问 | 极简 `ask` / `reply` 原语，无需预配复杂组织权限表 | 区分平级 peer 消息与受监督子任务 | 子代理同步返回结果给调用方当前上下文，零总线配置仪式 | 用极简同步只读 `oax ask` 替代现有的 `roles.json` + 三段式异步续办 |

---

## 三、关键技术澄清：“原生模式”指显示原生，绝非退回 `tmux` 注入通信

历史演进中必须严格区分三代方案，**绝对不能退回第一代用 `tmux` 传消息的老路**：

| 代际 | 做法 | 通信层（机器 ◀──▶ 机器） | 显示与交互层（人 ◀──▶ 终端） | 真实问题与结论 |
| --- | --- | --- | --- | --- |
| **第一代（已废弃 AgentBus v0）** | `TmuxConnector` 键盘注入 | 往 `tmux` pane 发 `send-keys` / `paste-buffer`，靠 `capture-pane` 抓屏判断结束 | 原生 CLI 跑在 pane 里 | **通信彻底不可靠（严禁回退）**：人机抢输入框、换行/弹窗误触、抓屏无法判断完成边界、关窗即断。已由 [发布门禁脚本](../../scripts/check-legacy-control-paths.sh) 明令禁止 |
| **第二代（历史实现，已移除）** | `Native Bridge` 协议中间人劫持 | 控制面 UDS API + Worker + `codex app-server` JSON-RPC | `codex resume --remote` 连自写的 [bridge.go](https://github.com/insky2017/OpenAgentX/blob/7afdd22e2d37373075ac55d2006c1dac244b30f5/internal/nativebridge/bridge.go)，拦截 `turn/start` 转 Task，再订阅广播做 [事件重排](https://github.com/insky2017/OpenAgentX/blob/7afdd22e2d37373075ac55d2006c1dac244b30f5/internal/nativebridge/event_order.go) | **通信可靠了，但界面被中间人拖垮**：自写 Bridge 欺骗官方 TUI 协议，引发 32MB 历史断连（[恢复记录](../design/2026-10-07-large-session-recovery.md)）、重建 `app-server` 后旧 endpoint 报废、回执上限、spinner 时序与 `uncertain` 锁死等一连串 Bug |
| **第三代（当前 main）** | **显示原生直连 + 通信结构化协议（前后台解耦）** | **100% 走结构化协议**：daemon UDS/HTTPS API ──▶ Worker ──▶ `codex app-server` JSON-RPC / `codex exec`（零 `tmux` 注入！） | **100% 官方原生直连**：`tmux` 里的 Codex TUI 直接连官方 `app-server`（或原生会话），**砍掉自写的 `Native Bridge` 协议劫持层** | **兼顾两者优点**：机器通信有结构化事件、幂等与持久回执（关掉 `tmux` 照常运行）；人手敲字走官方原生链路，不再被中间人改包搞崩 |

### 第三代“显示原生 + 通信结构化”具体怎么跑通？

```mermaid
flowchart LR
  subgraph Human["人机入口"]
    mobile["手机端 (Web PWA / oaxctl)"]
    tmux["电脑 tmux (官方原生 Codex TUI)"]
  end

  subgraph Control["结构化控制与通信层 (零 tmux 注入)"]
    orch["总指挥 Orchestrator"]
    daemon["OAX daemon (SQLite 账本 + UDS/HTTPS)"]
    worker["领域 Worker"]
  end

  subgraph Runtime["领域执行宿主 (如 pay-service)"]
    appserver["官方 codex app-server (常驻后台)"]
    fork["只读 codex exec / fork (秒级并发问答)"]
  end

  mobile -->|"HTTPS (滑动续期)"| daemon
  daemon <-->|"Task / Run"| orch
  orch -->|"纵向派单 oax dispatch"| daemon
  daemon -->|"UDS 长轮询"| worker
  worker -->|"JSON-RPC 控制与旁路订阅"| appserver
  tmux <-->|"官方原生直连 (--remote unix://app.sock)"| appserver
  worker -.->|"横向只读 oax ask (不抢主线程锁)"| fork
```

1. **纵向指挥与手机插话（结构化通信）**：手机或 `orchestrator` 发出的任务走 `OAX daemon` 写入 `Task/Run`，由领域 `Worker` 通过 JSON-RPC 直接调用后台常驻的官方 `codex app-server`（或 `codex queue` / `codex exec resume`）。全程是结构化协议，不经过 `tmux`，`tmux` 关了后台照样接单结算。
2. **电脑端 `tmux` 日常使用（显示与交互原生）**：`tmux` 窗口里的 Codex TUI 直接连向该领域官方 `app-server` 的 socket（不再经过 `Native Bridge` 中间人篡改 RPC）；`Worker` 只在旁路订阅 `app-server` 的事件通知同步运行状态，不当“中间人拦路虎”。
3. **横向平级 `oax ask`（无锁并发结构化查询）**：当 `rhythm` 调 `openagentx ask pay-service "回调字段是什么？"` 时，走本机 UDS 请求，目标端直接基于 `pay-service` 的工作目录、`ROLE.md`（或用 `codex exec fork <thread_id>` 读取当前会话快照）跑一次只读非交互 `codex exec`，把结构化输出直接同步返回给 `rhythm` 的 stdout。**既不碰 `tmux`，也不抢 `pay-service` 正在写代码的主会话锁。**

---

## 四、三大现实痛点的改进计划（分四步落地）

### 第一步：消除登录痛点（本机彻底免登录，远程滑动续期）

本步的身份边界、v6 部署基线、负向验收与切换顺序见[Step 1 设计与部署方案](2026-12-01-step1-auth.md)。

- **问题根源**：本机 CLI 令牌固定 30 天硬过期且不顺延（[service.go](../../internal/auth/cli/service.go)），内部协作凭据同样 30 天过期（[托管协作说明](../operations/managed-collaboration.md)），导致本机同用户看状态、开终端周期性瘫痪。
- **落地动作**：
  1. 本机 Unix Socket 启用 Linux 内核 `SO_PEERCRED` 校验：当调用方进程 UID 与 daemon UID 一致时，直接识别为本机 owner，**本机所有 CLI 命令与内部 Agent 调用 100% 免登录、无本地凭据文件、永不过期**。
  2. 远程 HTTPS（手机 Web PWA 与 `oaxctl`）保留密码认证，但支持**滑动续期（Sliding TTL）**，日常活跃使用自动顺延有效期。
  3. 移除受管内部协作绑定的 30 天硬性过期限制。

### 第二步：打通极简横向协作（同步 `openagentx ask`）

本机探测已完成。命令上线的前提是沙箱能读回已知源码值，并在实际写入时返回权限错误。[Step 2 契约和验收结果](2026-12-02-step2-ask.md)

- **问题根源**：现有 `collaborate` / `external` 需要预配组织级 `roles.json`（CAS 版本号）、双向 `peers` 绑定、5 个命令行参数，并把一次提问拆成“发信结轮 → 对方跑 Task → 新建续办 Task 唤醒”三段异步链路。
- **落地动作**：
  1. 新增同步只读命令 `openagentx ask <target-agent> "<问题>"`（支持 stdin 与 `@文件`，自动识别调用方身份并生成幂等请求 ID）。
  2. 目标端以只读模式执行单轮查询并直接把答案打印到调用方 stdout，让调用方在**同一轮上下文**里拿到接口事实继续工作。
  3. 给所有领域 Agent 配备统一薄 Skill，逐步弱化直至退役手工维护的 `roles.json` 与双套消息命令。

### 第三步：立起总指挥 `orchestrator` 与手机端控制入口
- **落地动作**：
  1. 将 [orchestrator](../../agents/orchestrator/ROLE.md) 切换至成熟的受管 Runtime 常驻运行，注入全局领域目录地图（各 Agent 职责与代码路径）以及 `openagentx status / dispatch / ask / steer / cancel` 工具说明。
  2. 优化手机端 Web 指挥台与 `oaxctl`：默认交互入口对准 `orchestrator`（自然语言下意图 → 总指挥拆解派单并汇总回报），同时提供清晰的各领域 Worker 状态卡片、产物文件只读预览及一键插话/停止入口。

### 第四步：Codex 前台去 `Native Bridge` 中间人化（保留后台结构化控制）
- **落地动作**：
  1. 将“TUI 直连官方 `codex app-server` + Worker 旁路观察与后台 RPC 派单”跑通并验证长会话、取消和重连稳定性（参考 [adapter.go](../../internal/runtime/codex/adapter.go) 现有 `app-server` 托管能力，剥离 [bridge.go](https://github.com/insky2017/OpenAgentX/blob/7afdd22e2d37373075ac55d2006c1dac244b30f5/internal/nativebridge/bridge.go) 的请求拦截与伪造回执逻辑）。
  2. 补齐异常未决状态（`uncertain`）的显式受控恢复命令，避免单次异常永久锁死领域 Worker。
  3. 全程严守底线：**只简化中间人桥接，绝不恢复任何 `tmux send-keys / paste-buffer / capture-pane` 控制路径**。
