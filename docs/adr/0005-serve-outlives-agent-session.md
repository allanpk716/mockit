# serve 脱离 agent 的进程树

serve 由 MCP 按需拉起,虽已 setsid 脱离会话,父进程仍是 MCP。宿主(终端管理器、agent 客户端)结束会话时按进程树清理,serve 一并被 SIGTERM。实测 2026 年 12 月的 5 次 serve 退出,时间与某个 agent 会话结束精确到秒吻合;此后用户再点审核链接就打不开。

故拉起分两级:MCP 启动一个中间进程,由它启动真正的 serve 后立即退出,serve 归 init/launchd 收养,不再属于任何 agent 的进程树。

电脑重启后 serve 不在的情形,由 MCP 启动时检查:有待审提交才在后台拉起。

## Considered Options

- 注册成开机自启服务(launchd / systemd / 计划任务):三个平台三套安装与卸载,还要处理与"停旧起新"的冲突;对"重启后、尚未打开任何 agent"这一种情形才更好,不值得默认做。
- 忽略 SIGTERM:正常关机与手工停止也会失灵。

## Consequences

- MCP 不再持有 serve 的进程句柄,"启动中退出"改为按 pid 判断;失败原因从 `logs/spawn.log` 取。
- 重启电脑后、打开任何接入了 mockit 的 agent 之前,旧链接仍打不开。这是已知取舍。
