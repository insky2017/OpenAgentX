# 路由者 Router

`openagentx serve --router-config /path/to/router.json` 在启动时加载模型配置。[内置角色](ROLE.md) 编译进程序，独立于总指挥和各领域负责人。无需登记业务 Worker 或打开常驻会话。角色更新随二进制发布，配置和密钥变更在服务下次启动后生效。

## 配置

从 [config.example.json](config.example.json) 复制私有配置，改成实际的模型地址和模型名。配置文件和密钥文件均由运行服务的用户持有，建议权限 `0600`，禁止组和其他用户访问。使用普通文件，不用符号链接。密钥只写入密钥文件。

| 字段 | 含义 |
| --- | --- |
| `endpoint` | 兼容 Chat Completions 的完整地址。仅回环 IP 字面量（如 `127.0.0.1`、`[::1]`）可用 HTTP。其余地址必须用 HTTPS。禁止用户名、密码、查询串和片段。 |
| `model` | 服务端提供的模型名，需支持严格 JSON Schema 结构化输出。 |
| `api_key_file` | 存放单行 API 密钥的文件，绝对路径或相对配置文件目录的路径。仅回环可省略。 |
| `timeout_seconds` | 一次模型请求的总超时，整数 1 到 120，默认 20。 |

外部 HTTPS 配置示例

```json
{
  "endpoint": "https://models.example.org/v1/chat/completions",
  "model": "routing-model",
  "api_key_file": "router.key",
  "timeout_seconds": 20
}
```

选择外部服务前，请确认允许向其发送用户选定的需求、任务意图、职责目录和就绪状态。每次请求只附带内置角色和本次输入。程序直连指定端点，不继承代理环境，不跟随重定向，不传递 Web 或 MCP 登录信息，不提供工具。配置文件最大 16 KiB，密钥文件最大 4 KiB，需求最大 64 KiB，目录与需求的 JSON 合计最大 1 MiB。

## 结果边界

- 只接收 HTTP 200 的 JSON 响应，响应体最多 256 KiB。必须有唯一一条 `assistant` 消息，`finish_reason` 为 `stop`。截断、拒答、工具调用、格式不符或目录外目标都会使本次选路失败。
- `message.content` 为 JSON 字符串。以下展示解码后的候选结果。不能确定分工时，模型返回空 `candidates` 和非空 `clarification`。无就绪目标时直接返回澄清项。
- 模型可以对单段跨域查询给出多项只读咨询建议。控制中枢负责复核授权、原文和当前目标，派单时沿用用户指定的意图。自动分发的多域需求应每行写一项完整且独立的工作，最多四项。多域变更应逐行标注 `负责人 ID: 本项原文`。存在共用约束或前后依赖时由编排者先明确分工。

```json
{
  "candidates": [
    {"target": "pay-service", "reason": "负责支付通知", "assignment": "核对支付通知是否发出"}
  ],
  "clarification": ""
}
```
