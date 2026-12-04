# systemd 单元

当前安装只从 [user/](user/) 取 daemon、Worker 两个用户级单元。总指挥也是常驻 Worker；`ask` 通过正式控制面入队，不需要独立 socket service。安装与校验见[用户级安装指南](../../docs/operations/openagentx-user-install-guide.md)。

[historical-system/](historical-system/) 保存旧系统级模板，仅供历史复核，请勿安装。
