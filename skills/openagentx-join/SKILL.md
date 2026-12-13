---
name: openagentx-join
description: OAX 接入旧名称的兼容入口。用户调用 $openagentx-join 时沿用标准 $oax-join 的本机草案、确认和离线准备流程。
---

这是 `$oax-join` 的兼容入口。单独输入 `$openagentx-join` 与单独输入 `$oax-join` 等效，沿用已有上下文，只补问缺项。

先将本 `SKILL.md` 的路径解析为真实路径，再读取其父目录的兄弟目录 `../oax-join/SKILL.md`，按该文件执行完整流程。安装位置可能是目录软链，不能按调用者当前工作目录解析相对路径。若共用说明缺失，停止并报告安装不完整，不猜测流程。

短入口的 `scripts` 是指向本目录脚本的相对软链。快速接入使用 `onboard.py`，原有 `prepare.py` 仍仅做离线准备。当前 turn 不能调用 resume/open 接管自己。
