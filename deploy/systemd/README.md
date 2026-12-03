# systemd 单元

当前安装只从 [user/](user/) 取四个同名用户级单元。daemon 和 Worker 常驻，总指挥只读询问由 socket 激活对应 service。安装与校验见[用户级安装指南](../../docs/operations/openagentx-user-install-guide.md)。

[historical-system/](historical-system/) 保存旧系统级模板，仅供历史复核，请勿安装。
