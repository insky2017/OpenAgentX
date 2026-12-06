# Batch E1：测试夹具隔离与权限确定性

- 基线：`2f5b87e`；仅修复夹具，生产 `RequirePrivate` 与权限校验未改。
- Python：远端 Unix socket 明确 `0600`、目录 `0700`；默认拦截 `systemd-run`，任何意外调用均令用例失败。唯一真实 user systemd 用例使用 UUID 自有单元、`--collect`、30 秒超时及范围限定清理，子进程继续受启动守卫保护。
- Go：凭据存储、Fleet 安全文件、网络 secret store 与网络配置的负向权限夹具显式 `Chmod`，保证 `umask 0077` 不改变预期的不安全输入。
- 验证：`umask 0002`、`0077` 下各运行 `python3 -m unittest tests/operations/test_oaxops.py`（各 11 项）及 `go test -count=1 ./...`，四轮退出码均为 0。Go 验证 PATH 前置 `/home/sky/tools/go/bin`；超时上限分别 120 秒和 600 秒。
- 清理：`systemctl --user list-units --all 'oaxops-runtime-*' --no-pager --no-legend` 与自有 `oaxops-event-test-*` 查询均退出 0 且输出为空。
- 边界：原 Console `network binding` 失败在两种 umask 全量验证中未复现，指定本地生命周期用例单跑也通过；没有改动该流程或生产权限。未部署、未改正式安装/服务/tmux，历史验收文件和冻结 ADR 未改。
- 首次工具诊断：最初 Go 启动因非交互 PATH 缺少 `go` 退出 127，明确工具路径后进行上述验证；此诊断保留于工具会话，不能当成代码测试失败。原始测试日志、退出码、版本及残留检查见下方目录，结构化结论见 `summary.json`。

原始证据：`/home/sky/.local/state/openagentx/validation/2026-12-06-engineering-ux/fixtures/`。

## 下一步

- 将本批提交合流，由主会话验证组合结果；本批不重复全量测试。
- 历史 Console 失败如再出现，应保留具体 diagnostic 和隔离日志后定位，不据本次未复现推断旧根因。
