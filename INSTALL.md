# 安装 mockit

支持 Windows（x64，ARM 电脑也能用）、macOS（Intel / Apple 芯片）、Linux（x64 / ARM64）。

## 给 AI 助手

用户让你安装 mockit 时，照这几步做。命令都不需要交互，也不需要 `sudo` 或管理员权限；要在用户自己的电脑上、以用户本人的身份运行，不要装进容器或临时沙箱。

1. **安装**。按系统运行一条：

   ```bash
   # macOS / Linux
   curl -fsSL https://github.com/allanpk716/mockit/releases/latest/download/install.sh | sh
   ```

   ```powershell
   # Windows，在 PowerShell 里运行
   irm https://github.com/allanpk716/mockit/releases/latest/download/install.ps1 | iex
   ```

   想先检查脚本，可以下载下来读完再运行，效果一样。需要访问 `github.com`，并写入用户目录（`~/.mockit`、`~/.claude.json`、`~/.claude`、`~/.codex`、`~/.agents`）；被沙箱拦住时，请用户批准后重试。
2. **自检**。没有 ✗ 且退出码为 0 就是成功；「serve 状态:未运行」是正常的。有 ✗ 就照那一行的提示修复，再自检一次。

   ```bash
   # macOS / Linux
   ~/.mockit/bin/mockit doctor
   ```

   ```powershell
   # Windows
   & "$env:LOCALAPPDATA\mockit\mockit.exe" doctor
   ```
3. **告诉用户结果**，并请用户**完全退出并重新打开** AI 助手，再说一句「用 mockit 给我出两个登录页方案，让我选」。你在当前会话里还看不到 mockit 的工具，这是正常的，不要因此重装，也不要手改配置文件。

你不是 Claude Code 或 Codex 时，还要做完下面的「其他 MCP 客户端」。

## 一条命令安装

**macOS / Linux**

```bash
curl -fsSL https://github.com/allanpk716/mockit/releases/latest/download/install.sh | sh
```

**Windows（PowerShell）**

```powershell
irm https://github.com/allanpk716/mockit/releases/latest/download/install.ps1 | iex
```

脚本做四件事：

1. 下载对应平台的程序，用 `SHA256SUMS.txt` 校验；
2. 放到 `~/.mockit/bin/mockit`（Windows 是 `%LOCALAPPDATA%\mockit\mockit.exe`）；
3. 运行 `mockit setup`：找到本机的 Claude Code 和 Codex，为它们注册 mockit（写的是程序的完整路径，所以不需要配 PATH）；
4. 为它们装上使用说明（技能），这样你说「出几个方案让我选」时，AI 知道该用 mockit。

重复运行是安全的，已经配好的会跳过。

可选环境变量：`MOCKIT_VERSION=v0.5.0` 指定版本，`MOCKIT_INSTALL_DIR` 改安装目录（仅 macOS / Linux）。

## 确认装好了

1. 完全退出 AI 助手再打开。
2. 运行 `~/.mockit/bin/mockit doctor`（Windows：`& "$env:LOCALAPPDATA\mockit\mockit.exe" doctor`），没有 ✗ 就行。
3. 对 AI 说：「用 mockit 给我出两个登录页方案，让我选」。能拿到链接并打开，就全部通了。

## 其他 MCP 客户端（Cursor 等）

先用上面的命令安装，再把这段加进该客户端的 MCP 配置，`command` 换成你机器上的完整路径：

```json
{"mcpServers": {"mockit": {"command": "/Users/你/.mockit/bin/mockit", "args": ["mcp"]}}}
```

再把 [AGENT-GUIDE.md](AGENT-GUIDE.md) 的内容加进它的规则或说明文件，让它知道怎么用。

不支持后台任务的工具，AI 发完链接就会停下；你在页面上选好后，回它一句「选好了」，它会去取结果。

## 手动安装

不能运行脚本时：

1. 在 [发布页](https://github.com/allanpk716/mockit/releases/latest) 下载：

   | 平台 | 文件 |
   |---|---|
   | Windows | `mockit-windows-amd64.exe` |
   | macOS Apple 芯片 | `mockit-darwin-arm64` |
   | macOS Intel | `mockit-darwin-amd64` |
   | Linux x64 | `mockit-linux-amd64` |
   | Linux ARM64 | `mockit-linux-arm64` |

2. 改名为 `mockit`（Windows 为 `mockit.exe`），放到一个固定的文件夹，以后不要移动。macOS / Linux 再运行 `chmod +x mockit`；macOS 用浏览器下载的，还要运行 `xattr -d com.apple.quarantine mockit` 解除拦截。
3. 在那个文件夹里运行 `./mockit setup`（Windows：`.\mockit.exe setup`）。

## 排障

先运行自检（命令见「确认装好了」），它会指出问题和办法。

下文的 `mockit …` 都要换成程序的完整路径，因为默认没有加进 PATH：macOS / Linux 是 `~/.mockit/bin/mockit`，Windows 是 `& "$env:LOCALAPPDATA\mockit\mockit.exe"`。

其余常见情况：

| 现象 | 原因与处理 |
|---|---|
| AI 说没有 mockit 工具 | 没有完全重启 AI 助手；或程序被移动过，重新运行一次 `mockit setup` |
| 本机能开，手机打不开 | 手机不在同一 Wi-Fi、路由器开了设备隔离，或防火墙拦了端口。Windows 首次弹出防火墙提示时要允许「专用网络」 |
| 本机点「虚拟局域网」链接打不开 | 许多虚拟局域网不允许电脑访问自己的虚拟地址，用「本机」链接 |
| 想固定用某个域名或 IP | 在 `~/.mockit/config.json` 写 `{"external_url": "my-pc.example.com"}`，不带 `http://` 和端口 |
| 报「serve 启动失败」 | 报错里有原因，多半是 `config.json` 写错；改好后重试即可 |
| 升级报「SHA256 校验不一致」 | 下载损坏，旧版本没有被动过，稍后重试 |
| 升级报「无法在安装目录创建临时文件」 | 程序放在了需要管理员权限的目录，重新运行一条命令安装即可换到用户目录 |
| 提示「本会话 MCP 版本旧于 serve」 | 升级后还没重启 AI 助手，功能不受影响，重启即可 |

## 升级

对 AI 说「升级 mockit」，或重新运行安装命令，也可以运行 `mockit upgrade`（同样要用完整路径）。完成后完全退出并重新打开 AI 助手。

从 0.4.0 及更早版本升上来：旧版用「裸命令 `mockit` + PATH」注册，仍然有效。想换成不依赖 PATH 的写法，重新运行一次安装命令即可。
