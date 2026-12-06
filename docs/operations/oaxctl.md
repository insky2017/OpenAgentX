# oaxctl 远程控制客户端

`oaxctl` 通过 HTTPS 查询、派发任务、追加消息、审批及取消任务，只依赖 Python 3 标准库。宿主维护使用 [oaxops](oaxops.md)。

## 首次使用

从 [仓库](https://github.com/insky2017/OpenAgentX) 获取 `clients/oaxctl`，以下安装命令在仓库根执行。原生 Termux 先安装 `python`、`coreutils`（`pkg install python coreutils`）。

```sh
install -Dm755 clients/oaxctl "$HOME/.local/bin/oaxctl"
export PATH="$HOME/.local/bin:$PATH"
if [ -n "${TERMUX_VERSION:-}" ]; then
  termux-fix-shebang "$HOME/.local/bin/oaxctl"
fi

OAXCTL_USER=owner oaxctl login
```

将 `owner` 换成你的账号，按提示输入密码。默认服务为 `https://agentx.oneaxe.cn`。自建服务请先 `export OAXCTL_URL=https://你的服务域名`，后续命令也使用同一地址。将 PATH 配置加入自己的 `~/.bashrc` 或 `~/.zshrc` 后，新终端即可使用。

要记住服务和用户名，可在 `${XDG_CONFIG_HOME:-$HOME/.config}/oaxctl/config.json` 保存 `{"url":"https://agentx.oneaxe.cn","username":"owner"}`。`OAXCTL_URL`、`OAXCTL_USER` 优先于文件配置。自动化可经受控环境传入 `OAXCTL_PASSWORD`，自定义 User-Agent 用 `OAXCTL_UA`。会话保存在 `${XDG_STATE_HOME:-$HOME/.local/state}/oaxctl/`，目录权限为 0700，文件为 0600。

首次登录或续期后，会话有效 14 天。用户主动操作且剩余不足 12 天时自动续期。仅打开后台页面或等待任务完成不会延长期限，登出立即撤销会话。

### 本机账号列表

版本说明：本页新增的 `user list`、`approve/reject/cancel` 及审批任务版本校验对应 `be63f6c` 候选，截至 2026-12-06 本批验收尚未部署。使用前须确认本机 CLI、远端服务及 oaxctl 已安装相应版本；旧服务不能提供本批新增的审批版本保护。实际安装基线见[发布流水](../reports/RELEASE-HISTORY.md)，候选见[本批交付](../reports/validation/2026-12-06-engineering-ux/DELIVERY.md)。

```sh
openagentx user list
openagentx user list --db /path/to/openagentx.db --json
```

列表只在本机读取现有数据库，不要求 owner 密码，不创建或迁移数据库。输出用户名、显示名称、角色、启用/禁用状态及创建/更新时间；JSON 的 `status` 为 `active` 或 `disabled`。账号和主体同时启用才显示为启用。查询不读取密码哈希、会话或其他凭据；本机数据库文件权限决定谁可以查看这些账号信息。

### 给远程读者开通与收回访问

在安装 OpenAgentX 的主机上，由本机 owner 运行下列命令，按隐藏提示输入 owner 密码和两次新账号密码。

```sh
openagentx user create --username report-reader --role viewer
```

读者以自己的用户名运行 `oaxctl login`，可用 `whoami`、`agents`、`tasks`、`show` 核对身份和读取结果。用完后，owner 运行 `openagentx user disable --username report-reader` 撤销该账号的会话。验证旧 Cookie 时，直接请求 `GET /api/auth/v1/session` 并检查 HTTP 401；`oaxctl whoami` 遇到 401 会尝试重新登录。

需要向总指挥发指令时，创建专用 `caller` 账号：

```sh
openagentx user create --username command-caller --role caller
OAXCTL_USER=command-caller oaxctl login
oaxctl dispatch orchestrator '请汇总各领域当前状态' --intent query
oaxctl say TASK_ID '补充问题'
```

`caller` 具有 viewer 的读取权限，只能向 `orchestrator` 派单或给它的任务追加消息，不能指定 `new_session`。向其他 Agent 写入，或执行取消、审批、结果验收、模型/网络设置及管理操作，服务端均返回 403。`user disable --username command-caller` 会立即撤销该账号全部有效 Web 会话，保留其他账号会话。

## 常用命令

```sh
oaxctl whoami
oaxctl agents
oaxctl tasks --agent pay-service
oaxctl show task-...
oaxctl dispatch pay-service '请只读核对当前状态' --intent query --wait
oaxctl say task-... '补充只读范围' --wait
oaxctl wait task-... --timeout 900 --interval 30
# 按 approvals[].task_id 找到目标任务的 approval_request_id
oaxctl get /api/observe/v1/overview
# 再从任务详情的 task.version 读取最新版本
oaxctl show task-...
oaxctl approve approval-... --expected-version 3
oaxctl reject approval-... --expected-version 3
oaxctl cancel task-... --expected-version 3
```

`agents` 显示就绪原因及能否立即执行，`--json` 输出详情。任务内容支持 `-`（stdin）或 `@文件`。`--intent` 必须符合实际任务：只读用 `query`，变更用 `mutation`。

`approve`、`reject` 和 `cancel` 只允许 owner/operator；caller/viewer 会收到 HTTP 403。三者均要求显式 `--expected-version`，使用刚读取的任务版本，服务端检查并发变更。审批写入成功表示决定已保存并进入投递流程，不能据此断言运行端已应用；取消返回 `cancel_requested` 时也需继续用 `show` 核对终态和实际效果。

## 断线与重试

`dispatch`、`say`、`approve`、`reject`、`cancel` 发送前会打印幂等键；除 `dispatch` 外同时打印版本。断线后先用 `tasks` / `show` 核对结果；确需重试时，把下面占位值替换为**首次的键、版本和原请求内容**，目标及 intent 也保持一致。`dispatch` 会重读 Agent 的 `organization_id`，若组织归属已变，应先核对原请求，不直接重派。

```sh
oaxctl dispatch AGENT_ID @/path/task.txt --intent query --key ORIGINAL_KEY
oaxctl say TASK_ID @/path/message.txt --key ORIGINAL_KEY --expected-version ORIGINAL_VERSION
oaxctl approve APPROVAL_ID --key ORIGINAL_KEY --expected-version ORIGINAL_VERSION
oaxctl reject APPROVAL_ID --key ORIGINAL_KEY --expected-version ORIGINAL_VERSION
oaxctl cancel TASK_ID --key ORIGINAL_KEY --expected-version ORIGINAL_VERSION
```

不要换键重派未知结果。`--wait` 到时仅退出客户端（exit 3），可用 `wait TASK_ID` 继续；不会取消任务。失败、取消或不确定终态为 exit 4，HTTP/配置/传输错误为 exit 2。HTTP 401 可重新 `login`；遇 403 或重定向，核对账户权限、HTTPS 入口及边缘策略。

HTTP 字段与安全边界见 [Web HTTP 客户端契约](../api/http-client.md)。
