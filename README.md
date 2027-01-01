# mockit

**让 AI 把几套页面方案直接交到你手上，你在电脑或手机上点开、挑一个，它接着干。**

你让 AI 助手（Claude Code、Codex 等）做界面时，它往往只能用文字描述方案，或者丢给你一堆本地 HTML 文件。mockit 补上中间这一步：

1. 你说：「用 mockit 给我出三个登录页方案，让我选。」
2. AI 做好页面，提交给 mockit，把审核链接贴给你。
3. 你点开链接，全屏来回对比，选一个，或者写几句要改什么。
4. AI 立刻收到你的决定，继续往下做。你不用回到对话里复述。（Codex 暂时不能自动唤醒，选好后回它一句「选好了」即可。）

mockit 是一个装在你自己电脑上的小程序，不需要账号，也不依赖任何云服务；页面只存在你的电脑里。

## 安装

**macOS / Linux**，在终端运行：

```bash
curl -fsSL https://github.com/allanpk716/mockit/releases/latest/download/install.sh | sh
```

**Windows**，在 PowerShell 运行：

```powershell
irm https://github.com/allanpk716/mockit/releases/latest/download/install.ps1 | iex
```

它会下载程序、核对校验和，再自动接好电脑上已有的 Claude Code 和 Codex。不需要自己改配置文件，也不需要管理员权限。

然后**完全退出并重新打开** AI 助手（只新开一个对话不够），安装就完成了。

用的是 Cursor 等其他支持 MCP 的工具，或者想手动安装，见 [INSTALL.md](INSTALL.md)。

## 第一次使用

对 AI 助手说：

> 用 mockit 给我出两个登录页方案，让我选。

它会回给你几个链接，**挑一个能打开的就行**：

| 链接 | 什么时候用 |
|---|---|
| 本机 `http://127.0.0.1:…` | 就在这台电脑上看 |
| 局域网 `http://192.168.…` | 手机或别的电脑，连着同一个 Wi-Fi |
| 虚拟局域网 `http://100.…` | 人在外面，设备登录了同一个 NetBird / Tailscale 网络（没有就不会出现） |

也可以先在电脑上打开，再点页面上的「换设备打开」，用手机扫二维码。

打开之后，底部有三个按钮：

- **选它**：就按这个做。
- **选它,要改**：方向对，但还要改。写清楚改什么，AI 改完会再给你看一轮，并附上你上一轮的意见。
- **打回**：都不合适。写清楚想要什么，AI 重新做。

## 遇到问题

先在终端运行自检，它会逐项告诉你哪里不对、怎么办：

```bash
~/.mockit/bin/mockit doctor          # Windows：& "$env:LOCALAPPDATA\mockit\mockit.exe" doctor
```

| 现象 | 怎么办 |
|---|---|
| AI 说没有 mockit 这个工具 | 把 AI 助手完全退出再打开；还不行就重新运行一次安装命令 |
| 手机打不开「局域网」链接 | 确认手机连的是同一个 Wi-Fi，而不是访客网络或流量；电脑防火墙弹窗要点「允许」；公司网络可能禁止设备互访 |
| 在本机点「虚拟局域网」链接打不开 | 正常现象：很多虚拟局域网不允许电脑访问自己的虚拟地址。用「本机」链接 |
| 隔天再打开，链接失效 | 对 AI 说「把刚才的 mockit 链接再发我一次」 |

## 升级与卸载

- **升级**：对 AI 说「升级 mockit」，或运行 `mockit upgrade`，然后重启 AI 助手。有新版时它会提醒一次，不会自动安装。
- **卸载**：运行 `claude mcp remove --scope user mockit`（Codex 是 `codex mcp remove mockit`），再删除 `~/.mockit` 和 `~/.claude/skills/mockit`（Codex 是 `~/.agents/skills/mockit`）。Windows 的程序在 `%LOCALAPPDATA%\mockit`。

## 安全须知

mockit 没有登录功能：**能连到你电脑的人，就能打开页面、替你做决定**。在家里或可信的办公网络里没问题；不要把它的端口暴露到公网。

在咖啡馆、共享办公这类不可信的网络里，可以改成只有本机能访问：新建 `~/.mockit/config.json`，写入 `{"addr": "127.0.0.1"}`，再重启电脑或结束 mockit 进程。

## 更多文档

- [INSTALL.md](INSTALL.md)：手动安装、其他 MCP 客户端、排障
- [AGENT-GUIDE.md](AGENT-GUIDE.md)：写给 AI 助手的使用说明
- [docs/reference.md](docs/reference.md)：配置项、HTTP 接口、数据目录、保留期、发版流程
- [docs/adr/](docs/adr/)：为什么这样设计
