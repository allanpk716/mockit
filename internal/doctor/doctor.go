// Package doctor 做只读自检:不启动、不停止 serve,也不改 agent 配置。
// 数据目录可写性用临时探针验证,探针文件/目录随后立即删除,不留状态。
package doctor

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mockit/internal/config"
	"mockit/internal/lifecycle"
	"mockit/internal/setup"
	"mockit/internal/upgrade"
)

// Options 是 doctor 的可注入依赖。
type Options struct {
	Stdout     io.Writer
	Config     *config.Config
	ConfigErr  error
	ConfigPath string
	DataDir    string
	Version    string
	SkillMD    []byte
	Setup      *setup.Options
	ExePath    func() (string, error)
	ProbeLock  func(dataDir string) (*lifecycle.Probe, error)
	Addresses  func() []string
}

// Run 执行自检。✗ 返回 1;只有 ! 或全部正常返回 0;参数错误返回 2。
func Run(args []string, opts *Options) int {
	if opts == nil {
		return 2
	}
	if len(args) != 0 {
		fmt.Fprintf(out(opts), "✗ 参数:doctor 不接受参数(得 %v)\n", args)
		return 2
	}
	fillDefaults(opts)
	if opts.Config == nil && opts.ConfigErr == nil {
		opts.ConfigErr = fmt.Errorf("未注入配置")
	}
	failed := false
	warn := func(format string, a ...any) {
		fmt.Fprintf(out(opts), "! "+format+"\n", a...)
	}
	fail := func(format string, a ...any) {
		failed = true
		fmt.Fprintf(out(opts), "✗ "+format+"\n", a...)
	}

	exe, exeErr := currentExe(opts)
	if exeErr != nil {
		fail("二进制:无法确定当前文件:%v", exeErr)
	} else {
		fmt.Fprintf(out(opts), "✓ 版本/二进制:%s,%s\n", opts.Version, exe)
	}

	if opts.ConfigErr != nil {
		fail("配置文件:%v", opts.ConfigErr)
	} else if err := opts.Config.Validate(); err != nil {
		fail("配置文件:%v", err)
	} else if pathExists(opts.ConfigPath) {
		fmt.Fprintf(out(opts), "✓ 配置文件:%s\n", opts.ConfigPath)
	} else {
		fmt.Fprintln(out(opts), "✓ 配置文件:不存在,使用默认值")
	}

	if err := checkWritable(opts.DataDir); err != nil {
		fail("数据目录:%v", err)
	} else {
		fmt.Fprintf(out(opts), "✓ 数据目录:可写(%s)\n", opts.DataDir)
	}

	var probe *lifecycle.Probe
	var err error
	switch {
	case opts.DataDir == "":
		err = fmt.Errorf("数据目录未配置")
	default:
		probe, err = opts.ProbeLock(opts.DataDir)
	}
	switch {
	case err != nil:
		fail("serve 状态:%v", err)
	case !probe.Exists:
		fmt.Fprintln(out(opts), "✓ serve 状态:未运行,第一次提交时会自动启动,不用管")
	case probe.LiveHeld() && probe.Alive:
		version := probe.Version
		port := 0
		if probe.Rec != nil && version == "" {
			version = probe.Rec.Version
		}
		if probe.Rec != nil {
			port = probe.Rec.Port
		}
		if version != opts.Version {
			warn("serve 状态:运行中,端口 %d,版本 %s,与本二进制 %s 不一致;请重启 agent 后再提交", port, version, opts.Version)
		} else {
			fmt.Fprintf(out(opts), "✓ serve 状态:运行中,端口 %d,版本 %s\n", port, version)
		}
	case probe.LiveHeld():
		fail("serve 状态:进程存活但 ping 不通,疑似卡死;请人工处置(结束该进程后重试,或手工运行 mockit serve 观察输出)")
	case probe.DeadResidue():
		warn("serve 状态:发现无持有者的 server.lock 残骸;下次启动会自动清理,不用手动删")
	default:
		warn("serve 状态:server.lock 状态不明;请手工检查 %s", lifecycle.LockPath(opts.DataDir))
	}

	checkAgents(opts, exe, fail)

	if opts.Addresses != nil {
		addresses := opts.Addresses()
		if len(addresses) == 0 {
			fail("可用地址:未找到;请检查网络,或配置 external_url")
		} else {
			fmt.Fprintf(out(opts), "✓ 可用地址:%s\n", strings.Join(addresses, ", "))
		}
	}
	if failed {
		return 1
	}
	return 0
}

func fillDefaults(opts *Options) {
	if opts.ExePath == nil {
		opts.ExePath = upgrade.CurrentExePath
	}
	if opts.ProbeLock == nil {
		opts.ProbeLock = lifecycle.ProbeLock
	}
}

func out(opts *Options) io.Writer {
	if opts.Stdout == nil {
		return io.Discard
	}
	return opts.Stdout
}

func currentExe(opts *Options) (string, error) {
	if opts.ExePath == nil {
		return upgrade.CurrentExePath()
	}
	return opts.ExePath()
}

func pathExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func checkWritable(dir string) error {
	if dir == "" {
		return fmt.Errorf("未配置")
	}
	if fi, err := os.Stat(dir); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("%s 不是目录", dir)
		}
		f, err := os.CreateTemp(dir, ".mockit-doctor-*")
		if err != nil {
			return fmt.Errorf("不能在 %s 创建临时文件:%w", dir, err)
		}
		name := f.Name()
		f.Close()
		if err := os.Remove(name); err != nil {
			return fmt.Errorf("清理临时探针 %s 失败:%w", name, err)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("读取 %s 失败:%w", dir, err)
	}
	// 目录尚不存在时找最近的已存在祖先验证可创建目录;只创建随即删除的
	// 唯一探针目录,不预创建数据目录本身。
	parent, err := nearestExistingDir(filepath.Dir(dir))
	if err != nil {
		return fmt.Errorf("不能确定 %s 的可写父目录:%w", dir, err)
	}
	tmp, err := os.MkdirTemp(parent, ".mockit-doctor-*")
	if err != nil {
		return fmt.Errorf("不能在 %s 创建数据目录:%w", parent, err)
	}
	if err := os.Remove(tmp); err != nil {
		return fmt.Errorf("清理临时探针 %s 失败:%w", tmp, err)
	}
	return nil
}

func nearestExistingDir(dir string) (string, error) {
	for {
		if fi, err := os.Stat(dir); err == nil {
			if !fi.IsDir() {
				return "", fmt.Errorf("%s 不是目录", dir)
			}
			return dir, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("找不到已存在的父目录")
		}
		dir = parent
	}
}

func checkAgents(opts *Options, exe string, fail func(string, ...any)) {
	w := out(opts)
	if opts.Setup == nil {
		fmt.Fprintln(w, "· agent:依赖未注入,跳过 MCP 与技能检查")
		return
	}
	detected := setup.Detect(opts.Setup)
	if len(detected) == 0 {
		fmt.Fprintln(w, "· agent:未检测到 Claude Code/Codex,跳过 MCP 与技能检查")
		return
	}
	for _, agent := range []setup.Agent{setup.ClaudeCode, setup.Codex} {
		if !detected[agent] {
			continue
		}
		switch agent {
		case setup.ClaudeCode:
			check := upgrade.CheckMCPConfig(opts.Setup.ClaudeConfigPath, exe)
			if setup.ClaudeMCPConfigured(opts.Setup.ClaudeConfigPath, exe) {
				fmt.Fprintf(w, "✓ Claude Code MCP:%s\n", opts.Setup.ClaudeConfigPath)
			} else {
				detail := check.Hint
				if check.State == upgrade.MCPOk {
					detail = "command 未指向当前二进制绝对路径"
				}
				fail("Claude Code MCP:%s;运行 mockit setup 修复", detail)
			}
		case setup.Codex:
			checkCodex(opts, exe, fail)
		}
		checkSkill(opts, agent, fail)
	}
}

func checkCodex(opts *Options, exe string, fail func(string, ...any)) {
	w := out(opts)
	var output string
	lookPath := opts.Setup.LookPath
	if lookPath == nil {
		lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	}
	if _, lookErr := lookPath("codex"); lookErr == nil {
		if opts.Setup.Run == nil {
			fail("Codex MCP:外部命令执行器未注入")
			return
		}
		stdout, stderr, err := opts.Setup.Run("codex", "mcp", "get", "mockit")
		if err != nil {
			output = strings.TrimSpace(stderr)
			if output == "" {
				output = strings.TrimSpace(stdout)
			}
			if output == "" {
				output = err.Error()
			}
		} else {
			output = strings.TrimSpace(stdout)
		}
	} else {
		path := setup.CodexDirConfigPath(opts.Setup)
		b, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				output = ""
			} else {
				fail("Codex MCP:读取 %s 失败:%v", path, err)
				return
			}
		} else {
			output = string(b)
		}
	}
	if setup.CodexOutputCorrect(output, exe) {
		fmt.Fprintln(w, "✓ Codex MCP:已配置")
		return
	}
	fail("Codex MCP:未配置或指向别处;运行 mockit setup,或在 ~/.codex/config.toml 加 [mcp_servers.mockit](command=%s,args=[\"mcp\"])", exe)
}

func checkSkill(opts *Options, agent setup.Agent, fail func(string, ...any)) {
	w := out(opts)
	path := setup.AgentSkillPath(agent, opts.Setup)
	b, err := os.ReadFile(path)
	switch {
	case os.IsNotExist(err):
		fail("%s 技能:不存在(%s);运行 mockit setup 写入", setup.AgentTitle(agent), path)
	case err != nil:
		fail("%s 技能:读取 %s 失败:%v", setup.AgentTitle(agent), path, err)
	case !bytes.Equal(b, opts.SkillMD):
		fail("%s 技能:与内嵌正本不一致(%s);运行 mockit setup 更新", setup.AgentTitle(agent), path)
	default:
		fmt.Fprintf(w, "✓ %s 技能:与内嵌正本一致(%s)\n", setup.AgentTitle(agent), path)
	}
}
