// Command mockit 是 mock 页面审核闭环服务:agent 经 MCP 提交,手机(NetBird)对比拍板,结果回传。
//
// 双模式单二进制:
//
//	mockit serve  — 常驻 HTTP server(页面展示、审核记录、清理);每机唯一
//	                实例(实例锁 D17:O_EXCL 建锁+OS 锁持有至退出)
//	mockit mcp    — stdio MCP server(agent 唯一提交/查询通道);工具调用时
//	                自动定位或拉起本机 serve(ensure-server 锁分离协议:只替换
//	                比自己旧的 serve、更新的直接复用,ADR 0001;冷启动经
//	                start.lock 互斥拉起)
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mockit/internal/config"
	"mockit/internal/doctor"
	"mockit/internal/lifecycle"
	"mockit/internal/mcp"
	"mockit/internal/netaddr"
	"mockit/internal/server"
	"mockit/internal/setup"
	"mockit/internal/upgrade"
)

// Version 是二进制版本;MCP 握手据此判断是否停旧起新。
const Version = "0.5.0"

// skillMD 是仓内技能正本,构建时内嵌(票 #12):install-skill 与后续升级
// 共用这一份,确保二进制内技能与 skills/mockit/SKILL.md 不会分叉。
//
//go:embed skills/mockit/SKILL.md
var skillMD []byte

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printHelp(os.Stdout)
		return 0
	}
	if isHelpCommand(args[0]) {
		if len(args) > 1 && knownCommand(args[1]) {
			printSubcommandHelp(os.Stdout, args[1])
			return 0
		}
		printHelp(os.Stdout)
		return 0
	}
	if isVersionCommand(args[0]) {
		fmt.Fprintln(os.Stdout, Version)
		return 0
	}
	// --help 必须在加载配置、清理 .old 或执行子命令前拦截:
	// `mockit serve --help` 不能真的起服务。
	if knownCommand(args[0]) && hasHelpFlag(args[1:]) {
		printSubcommandHelp(os.Stdout, args[0])
		return 0
	}

	switch args[0] {
	case "serve":
		if err := validateServeArgs(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "serve:", err)
			return 2
		}
		removeOldBinary()
		cfg, err := config.Load(args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			return 1
		}
		// --detach 是 MCP 拉起 serve 的两级中间进程(见 internal/mcp/detach.go):
		// 拉起真正 serve 后立即退出,让 serve 脱离 MCP 进程树。
		if mcp.HasDetachFlag(args[1:]) {
			return mcp.DetachServe(cfg)
		}
		return server.Serve(cfg)
	case "mcp":
		if err := validateMCPArgs(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "mcp:", err)
			return 2
		}
		removeOldBinary()
		cfg, err := config.Load(nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, "config:", err)
			return 1
		}
		return mcp.Run(cfg)
	case "wait":
		if err := validateWaitArgs(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "wait:", err)
			return 2
		}
		removeOldBinary()
		return runWait(args[1:])
	case "version":
		fmt.Println(Version)
	case "install-skill":
		removeOldBinary()
		return runInstallSkill()
	case "upgrade":
		removeOldBinary()
		return runUpgrade(args[1:])
	case "setup":
		opts, err := setup.Production(skillMD)
		if err != nil {
			fmt.Fprintln(os.Stderr, "setup:", err)
			return 1
		}
		return setup.Run(args[1:], opts)
	case "doctor":
		// doctor 承诺只读;这里不能触发启动时清理 .old。
		opts, err := productionDoctorOptions()
		if err != nil {
			fmt.Fprintln(os.Stderr, "doctor:", err)
			return 1
		}
		return doctor.Run(args[1:], opts)
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n运行 mockit help 查看帮助\n", args[0])
		return 2
	}
	return 0
}

func isHelpCommand(arg string) bool {
	return arg == "help" || arg == "-h" || arg == "--help"
}

func isVersionCommand(arg string) bool {
	return arg == "version" || arg == "-v" || arg == "--version"
}

func knownCommand(arg string) bool {
	switch arg {
	case "serve", "mcp", "wait", "version", "install-skill", "upgrade", "setup", "doctor":
		return true
	}
	return false
}

func hasHelpFlag(args []string) bool {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

// validateServeArgs 拒绝未知参数;--detach 由 MCP 拉起 serve 时使用。
func validateServeArgs(args []string) error {
	for _, arg := range args {
		if arg == "--detach" {
			continue
		}
		return fmt.Errorf("未知参数 %s(可用:--detach)", arg)
	}
	return nil
}

func validateMCPArgs(args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("未知参数 %s", args[0])
	}
	return nil
}

// validateWaitArgs 只做形状校验,--help 已在 run 前拦截。
func validateWaitArgs(args []string) error {
	_, _, err := parseWaitArgs(args)
	return err
}

func parseWaitArgs(args []string) (string, time.Duration, error) {
	id := ""
	timeout := mcp.WaitDefaultTimeoutSeconds
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--timeout":
			i++
			if i >= len(args) {
				return "", 0, fmt.Errorf("--timeout 需要秒数(1~%d)", mcp.WaitMaxTimeoutSeconds)
			}
			n, err := strconv.Atoi(args[i])
			if err != nil {
				return "", 0, fmt.Errorf("--timeout 无效:须为 1~%d 的整数秒,得 %q", mcp.WaitMaxTimeoutSeconds, args[i])
			}
			if n < mcp.WaitMinTimeoutSeconds || n > mcp.WaitMaxTimeoutSeconds {
				return "", 0, fmt.Errorf("--timeout 无效:须为 %d~%d 的整数秒,得 %d", mcp.WaitMinTimeoutSeconds, mcp.WaitMaxTimeoutSeconds, n)
			}
			timeout = n
		case strings.HasPrefix(arg, "--timeout="):
			value := strings.TrimPrefix(arg, "--timeout=")
			n, err := strconv.Atoi(value)
			if err != nil {
				return "", 0, fmt.Errorf("--timeout 无效:须为 1~%d 的整数秒,得 %q", mcp.WaitMaxTimeoutSeconds, value)
			}
			if n < mcp.WaitMinTimeoutSeconds || n > mcp.WaitMaxTimeoutSeconds {
				return "", 0, fmt.Errorf("--timeout 无效:须为 %d~%d 的整数秒,得 %d", mcp.WaitMinTimeoutSeconds, mcp.WaitMaxTimeoutSeconds, n)
			}
			timeout = n
		default:
			if strings.HasPrefix(arg, "-") {
				return "", 0, fmt.Errorf("未知参数 %s(可用:--timeout)", arg)
			}
			if id != "" {
				return "", 0, fmt.Errorf("只能给一个提交 id,得 %q 与 %q", id, arg)
			}
			id = arg
		}
	}
	if id == "" {
		return "", 0, errors.New("缺少提交 id")
	}
	return id, time.Duration(timeout) * time.Second, nil
}

func runWait(args []string) int {
	id, timeout, err := parseWaitArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wait:", err)
		return 2
	}
	cfg, err := config.Load(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcp.Wait(ctx, cfg, id, timeout, os.Stdout, os.Stderr)
}

func printHelp(w io.Writer) {
	fmt.Fprint(w, usageText())
}

func printSubcommandHelp(w io.Writer, command string) {
	text := map[string]string{
		"serve":         "用法: mockit serve [--detach]\n常驻 HTTP 服务;一般由 MCP 自动拉起,不用手动运行。--detach 在后台启动后立即返回。\n",
		"mcp":           "用法: mockit mcp\nstdio MCP 服务;由 agent 自动启动,不要在终端手动运行。\n",
		"wait":          "用法: mockit wait <id> [--timeout 秒]\n后台等待一条提交的裁决,已审后打印与 mockit_get_review 相同的结果。--timeout 默认 1500 秒,范围 1~86400;Ctrl+C/SIGTERM 退出码 130。\n",
		"version":       "用法: mockit version\n打印当前版本。\n",
		"install-skill": "用法: mockit install-skill\n写入用户级技能。已存在的 Codex 技能会一并更新;一般用 setup/upgrade 即可。\n",
		"upgrade":       "用法: mockit upgrade [--version vX.Y.Z] [--check]\n升级二进制与技能;--check 只查最新版本。\n",
		"setup":         "用法: mockit setup [--agent claude|codex]... [--dry-run]\n一键注册 MCP 与技能;--agent 限定接入方,--dry-run 只打印将要做什么。\n",
		"doctor":        "用法: mockit doctor\n只读自检:版本、配置、数据目录、serve、agent 注册与技能、可用地址。\n",
	}[command]
	if text == "" {
		printHelp(w)
		return
	}
	fmt.Fprint(w, text)
}

func usageText() string {
	return `mockit:让 AI 把页面方案交给你挑,你选完它接着做

第一次使用:
  mockit setup      一键注册 MCP 并安装技能
  mockit doctor     安装后自检

日常:
  mockit upgrade [--version vX.Y.Z] [--check]  升级到新发布版本
  mockit version    查看当前版本

由 agent 自动运行,一般不用管:
  mockit serve      常驻 HTTP 服务
  mockit mcp        stdio MCP 服务
  mockit wait <id> [--timeout 秒]  后台等待一条提交的裁决
  mockit install-skill  写入技能

示例:
  mockit setup
  对 AI 助手说:"用 mockit 给我出两个登录页方案,让我选"

文档:https://github.com/allanpk716/mockit
`
}

func productionDoctorOptions() (*doctor.Options, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("无法确定家目录: %w", err)
	}
	cfg, cfgErr := config.Load(nil)
	dataDir := filepath.Join(home, ".mockit")
	if cfgErr == nil && cfg != nil {
		dataDir = cfg.DataDir
	}
	setupOpts, err := setup.Production(skillMD)
	if err != nil {
		return nil, err
	}
	return &doctor.Options{
		Stdout:     os.Stdout,
		Config:     cfg,
		ConfigErr:  cfgErr,
		ConfigPath: filepath.Join(home, ".mockit", "config.json"),
		DataDir:    dataDir,
		Version:    Version,
		SkillMD:    skillMD,
		Setup:      setupOpts,
		ExePath:    upgrade.CurrentExePath,
		Addresses:  func() []string { return addressLines(cfg) },
	}, nil
}

// addressLines 给 doctor 列出可用地址;配置坏了时按默认配置枚举。
func addressLines(cfg *config.Config) []string {
	if cfg == nil {
		cfg = config.Default()
	}
	var out []string
	for _, a := range netaddr.List(cfg.ExternalURL, cfg.Addr) {
		out = append(out, a.Kind.Label()+" "+a.Host)
	}
	return out
}

func runInstallSkill() int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "install-skill:", err)
		return 1
	}
	claudeRoot, err := upgrade.DefaultSkillsRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "install-skill:", err)
		return 1
	}
	return installSkills(claudeRoot, filepath.Join(home, ".agents", "skills"), skillMD, os.Stdout)
}

func installSkills(claudeRoot, codexRoot string, content []byte, stdout io.Writer) int {
	path, err := upgrade.InstallSkill(claudeRoot, content)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// 标准输出第一行保持 Claude 技能路径,升级流程依赖这个契约。
	fmt.Fprintln(stdout, path)

	codexPath := upgrade.SkillPath(codexRoot)
	if !fileExists(codexPath) || sameInstallPath(path, codexPath) {
		return 0
	}
	if _, err := upgrade.InstallSkill(codexRoot, content); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, codexPath)
	return 0
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func sameInstallPath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, aerr := filepath.EvalSymlinks(a)
	rb, berr := filepath.EvalSymlinks(b)
	return aerr == nil && berr == nil && filepath.Clean(ra) == filepath.Clean(rb)
}

// runUpgrade 是 `mockit upgrade` 的薄转发:--check 只查最新版本(强制刷新);
// 默认(或带 --version vX.Y.Z,含降级)执行完整升级,依赖取生产默认值,
// 升级逻辑与测试都在 internal/upgrade。
func runUpgrade(args []string) int {
	check := false
	version := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--check":
			check = true
		case "--version":
			i++
			if i >= len(args) || args[i] == "" {
				fmt.Fprintln(os.Stderr, "--version 需要版本号,如 --version v0.3.0")
				return 2
			}
			version = args[i]
		default:
			fmt.Fprintf(os.Stderr, "未知参数: %s\n", args[i])
			fmt.Fprintln(os.Stderr, "运行 mockit help 查看帮助")
			return 2
		}
	}
	cfg, err := config.Load(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	if check { // 只查不装(--check 与 --version 同时给时以 --check 为准)
		res := upgrade.NewChecker(cfg.DataDir, Version).Check(context.Background(), true)
		fmt.Println(res)
		if res.State == upgrade.StateFailed {
			return 1
		}
		return 0
	}
	u, err := upgrade.ProdUpgrader(cfg.DataDir, Version)
	if err != nil {
		fmt.Fprintln(os.Stderr, "upgrade:", err)
		return 1
	}
	rep, err := u.Upgrade(context.Background(), version)
	if err != nil {
		fmt.Fprintln(os.Stderr, "upgrade:", err)
		return 1
	}
	fmt.Println(rep)
	return 0
}

// removeOldBinary 尽力清理同目录下升级残留的 <可执行名>.old(票 #12)。
// 会改安装目录的子命令调用;help/version/doctor 这类只读入口不调用。
func removeOldBinary() {
	exe, err := upgrade.CurrentExePath()
	if err != nil {
		return
	}
	upgrade.RemoveOldBinary(exe)
}

// 确保 lifecycle 包进入编译(锁文件读写助手,serve/mcp 共用)。
var _ = lifecycle.LockPath
