# mockit 参考手册

日常使用看 [README](../README.md) 就够了；这里是配置、接口和内部行为的完整说明。用词见 [CONTEXT.md](../CONTEXT.md)。

## 命令

程序默认不在 PATH 里，运行时把 `mockit` 换成完整路径：`~/.mockit/bin/mockit`，Windows 是 `& "$env:LOCALAPPDATA\mockit\mockit.exe"`。

| 命令 | 作用 |
|---|---|
| `mockit setup` | 接好本机已装的 Claude Code / Codex（注册 MCP、装技能）。`--agent claude` 只配一个，`--dry-run` 只看不改；可重复运行 |
| `mockit doctor` | 逐项自检，只读 |
| `mockit upgrade` | 升级。`--check` 只看版本，`--version vX.Y.Z` 指定版本（含降级） |
| `mockit version` | 打印版本 |
| `mockit install-skill` | 只写技能文件（升级流程使用） |
| `mockit wait <id>` | 等到用户裁决后输出结果并退出。由 AI 在后台运行，用来自动唤醒自己。`--timeout 秒`，默认 1500 |
| `mockit serve` | 审核页服务。平时由 MCP 自动拉起，不用手动运行 |
| `mockit mcp` | stdio MCP server，由 AI 助手启动 |

`serve` 一台机器只有一个实例；`mcp` 每个 agent 会话一个。MCP 找不到 `serve` 时自动拉起；`serve` 比 MCP 旧则停旧起新，更新则直接复用（[ADR 0001](adr/0001-serve-only-replaced-by-newer.md)）。`serve` 不随 agent 会话结束而退出（[ADR 0005](adr/0005-serve-outlives-agent-session.md)）；电脑重启后，只要还有待审提交，下一个启动的 agent 会自动把它拉起来。

## MCP 工具

行分隔 JSON-RPC 2.0（stdio）。工具调用并发处理，支持 `notifications/cancelled`。

| 工具 | 参数 | 说明 |
|---|---|---|
| `mockit_submit` | `title`（必填）、`note`、`previous_id`、`variants`（1~6 个，每个 `label` 必填，`html` 与 `path` 二选一） | 提交待审，返回 id 与各个审核链接 |
| `mockit_get_review` | `id`、`wait`（0~600 秒） | 取回裁决、批注和下一步；传 `wait` 时挂起到裁决或超时（优先用 `mockit wait`，见 [ADR 0006](adr/0006-links-as-final-message.md)） |
| `mockit_list` | `status`、`limit`、`all` | 提交简列，默认只列当前项目 |
| `mockit_upgrade` | `version`、`check_only` | 升级或查看版本，仅在用户明确要求时调用 |

单个候选 ≤20MB；zip 根目录必须有 `index.html`。

## 配置

优先级：默认值 < `~/.mockit/config.json` < 环境变量。文件可以不存在，键都可以省略。

| 键 | 环境变量 | 默认 | 说明 |
|---|---|---|---|
| `port` | `MOCKIT_PORT` | `8321` | 被占用时自动 +1，最多试 10 个 |
| `addr` | `MOCKIT_ADDR` | `0.0.0.0` | 监听地址。填 `127.0.0.1` 则只有本机能访问 |
| `data_dir` | `MOCKIT_DATA_DIR` | `~/.mockit` | 数据目录，支持 `~` |
| `page_retention_days` | `MOCKIT_PAGE_RETENTION_D` | `14` | 页面保留天数，从提交时算起 |
| `decision_retention_days` | `MOCKIT_DECISION_RETENTION_D` | `90` | 裁决记录和选中候选的保留天数，从裁决时算起 |
| `external_url` | 无 | 空 | 额外的固定地址，排在链接列表最前。**只填域名或 IP**，不带 `http://` 和端口 |
| `update_check` | 无 | `true` | 每 24 小时至多查一次新版，只提醒不安装 |

改完配置要重启 `serve`（结束 mockit serve 进程即可，下次使用自动拉起）和 AI 助手。

## 可用地址怎么来的

每次输出链接时实时枚举网卡（[ADR 0003](adr/0003-offer-every-usable-address.md)）：

- **固定地址**：`external_url`，配置了才有。
- **本机**：`127.0.0.1`。
- **局域网**：私有网段地址，默认出口网卡排在前面；Docker、WSL、虚拟机的网桥会被忽略。
- **虚拟局域网**：`100.64.0.0/10`，或 WireGuard / Tailscale / ZeroTier / NetBird 等隧道网卡上的地址。

公网地址不会列出。

## 裁决

| 页面按钮 | `decision` | `needs_changes` | 批注 |
|---|---|---|---|
| 选它 / 通过 | `choose` / `approve` | 否 | 可选 |
| 选它,要改 / 要改 | `choose` / `approve` | **是** | 必填 |
| 打回 | `reject` | 否 | 必填 |

批注上限 2000 字。裁决是终态，不能改；要改就重新提交，并用 `previous_id` 指明上一轮。拿到链接的任何人都能裁决，先到先得。

## 保留期

启动时和之后每 24 小时清理一次：

- 满 14 天：未审的整条删除；已审的删掉没被选中的候选页面，**选中的候选保留**；打回的页面全部删除。
- 裁决满 90 天：记录和选中的候选一起删除。
- 页面上「钉住」的提交不清理。

## HTTP 接口

| 路由 | 用途 |
|---|---|
| `GET /` | 提交列表 |
| `GET /s/{id}` | 提交详情 |
| `GET /s/{id}/v{n}` | 候选全屏对比与裁决 |
| `GET /raw/{id}/{n}/...` | 候选的静态文件 |
| `GET /api/submissions` | 列表，可带 `status`、`project`、`limit` |
| `POST /api/submissions` | 提交（MCP 使用） |
| `GET /api/submissions/{id}` | 详情，可带 `wait`（0~600 秒） |
| `POST /api/review` | 裁决 |
| `POST /api/pin` | 钉住 / 取消 |
| `GET /api/addresses` | 当前可用地址 |
| `GET /api/qr?u=` | 可用地址的二维码 |
| `GET /ping` | 存活与版本 |
| `POST /shutdown` | 停止，需要 `server.lock` 里的 token |

接口对旧版 MCP 只加不改不删。

## 安全边界

- 没有鉴权（`/shutdown` 除外）。默认监听所有网卡，**同一网络内的任何设备都能访问**，不要暴露到公网；不可信网络里把 `addr` 设为 `127.0.0.1`。
- 候选页面与审核页同源，候选里的脚本理论上能调用裁决接口。只提交自己的 AI 生成的页面，不要提交来源不明的 HTML。
- 服务不主动推送，也不做构建。

## 数据目录

```
~/.mockit/
├── bin/mockit         # 程序（macOS / Linux 默认安装位置）
├── config.json        # 可选配置；位置固定，不随 data_dir 改变
├── mockit.db          # SQLite：提交、候选、裁决
├── server.lock        # serve 运行时存在：端口、pid、版本、token
├── logs/serve.log     # 运行日志
├── logs/spawn.log     # 最近一次自动拉起的报错
└── <提交 id>/v1/…     # 候选页面
```

## 开发与发版

```bash
go build -o mockit .   # 依赖已 vendor，离线可构建
go test ./...
```

推送 `v*` tag 触发 GitHub Actions：测试 → 版本核对 → 五平台构建 → 发布 release。打 tag 前要把 `main.go`、`internal/mcp/mcp.go`、`internal/server/server.go` 三处 `Version` 改成同一版本，不一致会失败。`./scripts/release.sh` 只在本地组装核对，不发布。

## 已知取舍

- 端口被占而改变后，之前给出的链接失效；让 AI 重新取一次链接即可，提交仍在。
- 电脑重启后、打开 AI 助手之前，旧链接打不开。
- `serve` 异常退出且进程号恰好被别的程序复用时，`server.lock` 不会自动清理，需手工删除。
