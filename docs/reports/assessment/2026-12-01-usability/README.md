# OpenAgentX 用户易用性评估（2026-12-01）

评估基线为 `5cbb742`。下文保留修正前实际运行 `openagentx`、`oaxctl`、`oaxops` 帮助和状态命令时观察到的问题。首批状态诊断与文档修正的安装情况、验证结果和剩余问题见[交付记录](../../validation/2026-12-01-cli-status/DELIVERY.md)。

## 一、最影响日常使用的问题（建议优先处理）

### 1. 状态查询把不同故障都指向重新登录

- **现象 / 证据：**
  - 当前环境检查发现 `~/.openagentx/credentials.json` 不存在。执行 `openagentx agent status` 返回 `Agent 登录不可用: CLI credential not found；运行 openagentx console login --socket /home/sky/.openagentx/run/openagentx.sock --credentials /home/sky/.openagentx/credentials.json`（exit 1）；执行 `openagentx fleet status` 返回 `Fleet CLI session failed: CLI credential not found; run openagentx console login`（exit 1）。
  - 改为一个不存在的 socket 后，旧版两条命令仍建议登录。本机文件缺失的原因无法从这一现象确定。
  - CLI 令牌默认和最长有效期均为 30 天。鉴权会核对撤销状态、绝对到期时间和用户权限，并记录最近使用时间。到期时间在签发时确定。[CLI Token 服务](../../../../internal/auth/cli/service.go)
  - 登录入口藏在 `openagentx console login` 子命令下，而报错信息在默认配置路径下仍把 `--socket` 和 `--credentials` 的完整绝对路径一并打印，命令冗长。
- **建议：**
  - 缺凭据或凭据失效时指向显式的 `openagentx console login`。默认 profile 给短命令，显式路径覆盖随诊断保留。控制面无法连接时检查服务或 socket，权限不足时说明角色和权限。写操作沿用原有的幂等和结果核对流程。

### 2. 缺少一屏看清整体状态和日志的入口

- **现象 / 证据：**
  - 运行 `openagentx status` 与 `openagentx doctor` 均返回 `Unknown command`（exit 1）。
  - 当时的安装指南把服务状态、两组日志、`schema verify` 和 Fleet 状态列在同一个代码块。`schema verify` 打开 SQLite 后可能初始化或迁移数据库，适用于显式安装或升级。[安装与启动指南](../../../operations/openagentx-user-install-guide.md)
- **建议：**
  - 用 `openagentx status` 诊断本机服务、所选 socket 和登录。只有从控制面读回才能报告 Worker 状态，无法读取时显示“未知”。已登录用户从 `openagentx overview` 查看任务与阻塞原因。
  - 增加 `openagentx agent logs <id>`，替代手工拼写冗长的 `journalctl --user -u openagentx-worker@<id>.service` 命令。

### 3. 帮助信息不全、顺序混乱且报错不一致

- **现象 / 证据：**
  - [新会话交接指南](../../../operations/agent-new-session.md) 已记载 `openagentx agent new-session`，但当前已安装 CLI 执行 `openagentx agent --help` 未列出该子命令；执行 `openagentx agent new-session --help` 仅输出通用 `agent` 用法并以 exit 2 退出（注：`new-session` 源码交付记录尚在未安装批次，帮助与文档在用户侧呈现脱节）。
  - `openagentx agent --help` 第一行先列出高风险的 `remove`，其次才是 `add`、`join`、`open|pause|resume|status`，与日常使用频率不匹配。
  - 顶层 `openagentx help` 只列命令格式，每个子命令缺少一句话用途说明；输入未知命令（如 `openagentx status`）时直接报 `Unknown command`，不提示相近命令。
  - 报错语言混用：`openagentx agent status` 输出中文（`Agent 登录不可用: ...`），而 `openagentx fleet status` 输出英文（`Fleet CLI session failed: ...`）。
- **建议：**
  - 补全帮助信息并按日常使用顺序重排（把高频创建、打开、状态放在前面，破坏性操作放后）。
  - 为顶层帮助的每个子命令补充一句话说明，并为输错命令增加相近命令拼写建议。
  - 统一同类 CLI 错误提示的语言与格式。

## 二、入口与概念过多

### 1. 工具、层级与流程入口分散

| 现状 | 问题 | 建议 |
| --- | --- | --- |
| 存在 3 个 CLI：`openagentx`（Go）、[oaxctl](../../../operations/oaxctl.md)（Python，远程控制）、[oaxops](../../../operations/oaxops.md)（Python，宿主运维） | 普通用户初上手时不容易分清各自适用场景 | 保留各自独立边界，在 `openagentx help` 开头明确一句话说明三个工具的分工 |
| 日常命令 `agent` 与底层 `fleet` / `console` / `serve` / `worker` / `schema` 在顶层帮助同级平铺 | 用户难以找到与当前任务对应的命令 | 优先展示日常入口，详见[快速开始](../../../operations/openagentx-user-install-guide.md#快速开始) |
| `external` 与 `collaborate` 共用通信协议 | 用户需要区分在原宿主收信与 Worker 托管投递 | 按场景给出[调用示例](../../../operations/managed-collaboration.md) |
| “日常恢复”可能指重新打开终端，也可能指启动后台 | 二者的影响范围不同 | 关闭 Codex 前台后用 `agent open <id> --native`，单个 Worker 已暂停用 `agent resume <id> --no-open`，整队启动用 `fleet up`。见[日常使用](../../../operations/openagentx-user-install-guide.md#7-日常使用) |

### 2. 协作命令参数过多

- **现象 / 证据：** 根据 `openagentx collaborate --help` 输出，发起一次只读咨询需要同时传入 `--agent --to --scope --key --content-file` 五组参数。
- **建议：**
  - `--key` 支持默认自动生成并在输出中回显，方便用户或脚本在断线重试时复用。
  - 正文输入支持直接参数、`-`（stdin）和 `@文件`，与 `oaxctl` 的交互习惯保持一致。
  - 使用 `collaborate instructions --agent <id>` 获取填好身份和路径的命令。权限与身份继续由受管绑定验证。

## 三、文档：用户手册与交付证据混杂，且存在失效命令

- **现象 / 证据：**
  - [安装与启动指南](../../../operations/openagentx-user-install-guide.md) 全文共 1121 行，其中第 653 行起约 470 行均为“附录 A：本机迁移验证记录”（历史问题排查和演练流水）。
  - [README](../../../../README.md) 前半部分主要堆叠版本基线、commit SHA、评估报告和交付验证链接，“首次初始化”排到第 76 行之后；各操作指南中也普遍穿插 commit 号和验收报告链接。
  - 评估时 README 的发布步骤引用了缺失的 `scripts/check_docs.py`。这个问题也记录在[早期部署评估 OPS-02](../2026-09-23/06-deployment-and-observability.md)。
- **建议：**
  - 用户面向文档按任务场景重写与组织，拆分出清晰的“首次安装”、“日常使用”、“故障排查”，并在 README 开头放置“5 分钟上手”。
  - 所有版本 SHA、交付声明、审计边界和历史验证流水统一收归 `docs/reports/`，避免混入操作步骤。
  - 删除 README 中失效的 `python3 scripts/check_docs.py` 命令，或实际补全该检查脚本。

## 四、功能层面影响便捷性的缺口

### 1. Web 端缺乏统一的结果文件预览与下载

- **现象 / 证据：** [AGY 日用说明](../../../operations/agy-daily-workflow.md) 明确写明，执行结束后用户需自行到该 Agent 的工作目录检查实际文件，“当前Web没有统一文件预览/下载入口”。这导致用户在 Web 端点击“接受结果”或“结果有问题”前必须切回终端或文件管理器核对。
- **建议：** 在 Web 任务结果区域补充当前任务或工作目录相关产物的只读列表、文本预览与下载入口。

### 2. `oaxctl` 首次配置步骤偏繁琐

- **现象 / 证据：** [oaxctl 使用指南](../../../operations/oaxctl.md) 的“首次使用”要求手动建立配置目录并用 heredoc 创建 `config.json`（填入 `url` 和 `username`）后再执行 `oaxctl login`。
- **建议：** 默认服务用 `OAXCTL_USER=owner oaxctl login`，自建服务另设 `OAXCTL_URL`。持久化 JSON 配置作为可选项。[客户端实现](../../../../clients/oaxctl)

### 3. 本地备份与历史残留较多

- **现象 / 证据：** 本机检查显示，`~/.openagentx/workers/` 下留有 `oneaxe-pay.yaml.bak`、`quote-service.yaml.bak` 以及旧名 `oneaxe-pay.env`；`~/.openagentx/` 下留有 `web.before-codex-6b68eeb`；仓库 `bin/` 目录下留有 `openagentx.pre-t10-health-20260905T090607+0800` 和 `openagentx.pre-t10-p0-20260905T083731+0800` 两个历史二进制备份。
- **建议：** 在 `openagentx doctor`（或专门清理子命令）中纳入残留备份与旧配置检测，先输出只读预览清单，再由用户显式确认是否清理。

## 五、建议的推进顺序

1. 首批修正三个状态入口和日用指引。验收检查缺凭据、连接失败、权限不足的提示和正常读回，并核对顶层诊断的本地文件和业务数据副作用。
2. 再根据使用反馈调整帮助分组、日志入口和快速上手篇幅。
3. Web 结果预览单独评估任务产物归属与读取权限。
