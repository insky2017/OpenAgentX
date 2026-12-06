# 三层对话载入优化：独立 V 验证

- 结论：本批隔离验收通过。双 umask 全仓门禁、真实 HTTPS/Chromium 34 项、最终步骤提示 6 项、同候选维护副本验证均通过。没有正式部署、正式派单或模型执行。
- 最终源码 `42378a07d0c396c185455eb74f66f3c580374052`，tree `2b4e5d84148834e416fda25aa932262a556529fd`。Go 工件由 `5ea20f4` 构建；后续仅测试/报告和 Web 提示变化，非测试 Go diff 为空。
- 最终 CLI：`candidate/openagentx`，SHA-256 `0a38235e97a39be6ccb887bfccc0acced59c365a8e0ba0f4bef50661c72c607e`。最终 Web：`candidate/web-steps`，`assets/app.js` SHA-256 `9608e13f49e5bb46d7507b0fe0402b6deea3c2ca031dac7a3b6643fce48677c0`。全文件清单见证据 `candidate-files-final.json`。旧 Web 保留在 `candidate/web`，不得混作最终版本。
- 证据根：`/home/sky/.local/state/openagentx/validation/2026-12-06-dialogue-loading/v/`。完整命令、退出码、耗时、首次失败和复验归属见本目录 `summary.json` 与该证据根各 JSON/log；全部证据仅包含脱敏诊断与生成夹具。

## 门禁与真实行为

| 项目 | umask 0002 | umask 0077 | 证据 |
| --- | --- | --- | --- |
| `go test -count=1 ./...` | 0 | 0 | `gates-retest.json`，源码 be27234 |
| `go vet ./...` | 0 | 0 | 同上 |
| `./scripts/check-legacy-control-paths.sh --release` | 0 | 0 | 同上 |
| `npm --prefix web test` / `run build` | 0 / 0 | 0 / 0 | `web-steps-gates.json`，最终源码42378a0 |
| Python oaxops / oaxctl | 0 / 0 | 0 / 0 | `gates.json`；此文件早期 Go hash 已被上述最终CLI hash取代 |

- `https-candidate-08/`：真实 daemon、流式 TLS 反代、Chromium 桌面1280×800与手机390×844。验证不等SSE首屏、四条渐进、缓存回切下一动画帧无空白、终态零详情重拉、全局waiting不因切频道重拉、步骤60/before分页、历史按钮/顶部分页滚动保持、owner实际派单、caller/viewer实际403、离线禁写、真实SSE跨频道新任务、退出延迟/失败即时清空、旧请求不恢复、换账号和任意观察401清空。
- `https-steps-final/`：最终新Web验证“展开加载→已载入60步→130步”，桌面/手机6项通过，并实际查看截图。按钮历史分支采用真实DOM click，避免浏览器滚动到按钮时提前触发自动历史分支；移动频道与步骤用真实触控。logout503与401为受控传输故障，其余API由真实daemon响应。
- `maintenance-refusals.json`：候选CLI分别拒绝空闲原生SQLite连接、旧版daemon、新版daemon，schema仍7。`heartbeat-network-boundaries.log`及真实协议夹具证明5次纯续租Journal增长0，状态/健康变化增长2，网络确认与状态一致性通过。

## 性能对照与统计口径

同生成夹具总计100任务，总指挥8条；旧版limit10实际载入8条（4+4两批），新版首屏4条一批。每个Observe请求人为延迟120ms，最新详情800ms，SSE首响应1500ms，旧新版一致。以下是单次隔离测量，含登录，不能外推为公网时延或硬件保证。

| 可见阶段 | 旧版桌面 / 手机 | 候选桌面 / 手机 |
| --- | --- | --- |
| 摘要可见 | 4694 / 3800 ms | 1192 / 1122 ms |
| 首个完整详情可见 | 首次渲染已完成全部8条 | 1391 / 1308 ms |
| 最新完整详情可见 | 4766 / 3861 ms | 2209 / 2121 ms |
| 完整详情时累计API请求 | 16 / 16 | 12 / 12 |
| 回切新增详情请求 | 8 / 8 | 0 / 0 |

- 不含登录的串行依赖阶段：旧版 overview→SSE open→列表→详情批1→详情批2，共5段；新版摘要1段、首个完整详情 overview→列表→详情，共3段。后台waiting/delegated并行请求不计入串行链。缓存结果是下一动画帧已显示，不把“0ms”当绝对时钟测量。
- 真实响应：旧limit60原始13620B，新limit0原始3451B，减少约74.7%；新limit0协商gzip435B，相对旧传输减少约96.8%。同limit60原始13620B经服务端gzip866B；gzip收益与删减事件收益分别记录，不承诺原始JSON减少85%。SSE首块2048B约1.52s（其中1.5s为人为延迟），无Content-Encoding且逐块flush。
- 只读静态正式备份186任务逐行/EXISTS等价：旧OR中位10.120ms，新UNION0.120ms，EXISTS0.016ms；受缓存、顺序和并发负载影响。EXPLAIN新版按task/run索引seek，多Run/游标边界通过；旧版OR的宽类型搜索作为被优化对照保留。

## 维护结果、失败与边界

- 最终候选独立备份副本预览未改变任何业务字段；确认清理+VACUUM退出0、161.51s。Journal3178528→112088，心跳3156181→89741，删除3066440；文件1254543360→47558656B，回收约96.2%。最大sequence3245803、schema7、所有业务表（含sqlite_sequence）与非心跳逐字哈希一致，integrity_check=ok。
- 首次Go门禁失败分别来自临时目录权限与旧心跳计数测试契约；修复为显式0700及真实lease/时间/身份/ACK断言后双umask全仓通过，未放宽产品维护权限。首次缺npm依赖的构建失败及各浏览器夹具失败全部保留；详细原因/修复路径在summary.json。
- 第一次维护编排在预览成功后收到SIGTERM（exit143），来源未确认，根代理确认未发清理信号；没有据此写成功。首次续行比较又因JSON list/Python tuple表示差异失败，两份落盘JSON全字段一致。保留全部失败，统一表示并严格全字段复验后，以独立进程会话执行confirm并重新哈希，最终结果已独立实证。
- 所有自建HTTPS/Chromium/维护进程已结束，`oaxops-runtime-*`为0个loaded unit。冻结ADR diff为空；正式宿主/安装件/新外部pane保护对比由主代理汇总，本报告不将并发外部变化归因于本批。

## 下一步

- 主代理合入本验证提交，核对本目录 `sha256sum -c SHA256SUMS`，使用上述最终CLI与`web-steps`路径汇总候选交付。
- 本批没有部署；正式切换须沿用原任务授权边界及独立运行工件验收。
