// Package setup 把 mockit 装进本机 agent:注册 MCP、写入技能。所有外部
// 命令与用户级路径都可注入,测试不依赖真实 HOME,也不调用真实
// claude/codex。
package setup

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"mockit/internal/upgrade"
)

// Agent 是 setup 支持的接入方。
type Agent string

const (
	// ClaudeCode 是 Claude Code。
	ClaudeCode Agent = "claude"
	// Codex 是 Codex CLI。
	Codex Agent = "codex"
)

// CommandRunner 执行一个外部命令并收集输出。返回值按 stdout、stderr、
// error 顺序;测试用它替代真实 claude/codex。
type CommandRunner func(name string, args ...string) (string, string, error)

// Options 是 setup 的可注入依赖。
type Options struct {
	Stdout           io.Writer
	ClaudeConfigPath string
	ClaudeDir        string
	ClaudeSkillsRoot string
	CodexDir         string
	CodexSkillsRoot  string
	SkillMD          []byte
	ExePath          func() (string, error)
	LookPath         func(string) (string, error)
	Run              CommandRunner
	Now              func() time.Time
}

// Production 返回生产默认路径与外部命令实现。路径集中在这里装配,
// 包内逻辑只使用注入值。
func Production(skillMD []byte) (*Options, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("setup: 无法确定家目录: %w", err)
	}
	return &Options{
		Stdout:           os.Stdout,
		ClaudeConfigPath: filepath.Join(home, ".claude.json"),
		ClaudeDir:        filepath.Join(home, ".claude"),
		ClaudeSkillsRoot: filepath.Join(home, ".claude", "skills"),
		CodexDir:         filepath.Join(home, ".codex"),
		CodexSkillsRoot:  filepath.Join(home, ".agents", "skills"),
		SkillMD:          skillMD,
		ExePath:          upgrade.CurrentExePath,
		LookPath:         exec.LookPath,
		Run:              runCommand,
		Now:              time.Now,
	}, nil
}

// Run 执行 `mockit setup`。失败项彼此独立,任一失败都继续处理其余项;
// 有失败返回 1,参数错误返回 2,没检测到 agent 不算失败。
func Run(args []string, opts *Options) int {
	if opts == nil {
		return 2
	}
	w := opts.Stdout
	if w == nil {
		opts.Stdout = io.Discard
		w = opts.Stdout
	}
	req, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(w, "✗ 参数:%v\n", err)
		return 2
	}
	fillDefaults(opts)

	exe, exeErr := currentExe(opts)
	if exeErr != nil {
		fmt.Fprintf(w, "✗ 二进制:无法确定当前可执行文件:%v\n", exeErr)
		fmt.Fprintln(w, nextSteps())
		return 1
	}
	fmt.Fprintf(w, "✓ 二进制:%s\n", exe)

	selected := req.agents
	detected := Detect(opts)
	if len(selected) == 0 {
		selected = detected
	} else {
		filtered := map[Agent]bool{}
		for agent := range selected {
			if detected[agent] {
				filtered[agent] = true
			} else {
				fmt.Fprintf(w, "· 未检测到 %s,跳过\n", AgentTitle(agent))
			}
		}
		selected = filtered
	}
	failed := false
	for _, agent := range []Agent{ClaudeCode, Codex} {
		if !selected[agent] {
			continue
		}
		var err error
		switch agent {
		case ClaudeCode:
			err = setupClaude(exe, req.dryRun, opts)
		case Codex:
			err = setupCodex(exe, req.dryRun, opts)
		}
		if err != nil {
			failed = true
			fmt.Fprintf(w, "✗ %s:%v\n", AgentTitle(agent), err)
		}
	}

	// 技能与 MCP 分开报告:一个失败不影响另一个 agent 继续。
	for _, agent := range []Agent{ClaudeCode, Codex} {
		if !selected[agent] {
			continue
		}
		root := opts.ClaudeSkillsRoot
		if agent == Codex {
			root = opts.CodexSkillsRoot
		}
		claudeSkill := upgrade.SkillPath(opts.ClaudeSkillsRoot)
		codexSkill := upgrade.SkillPath(opts.CodexSkillsRoot)
		if agent == Codex && selected[ClaudeCode] && sameSkillPath(claudeSkill, codexSkill) {
			fmt.Fprintf(w, "✓ Codex 技能:已配置(与 Claude Code 指向同一处)\n")
			continue
		}
		if err := installAgentSkill(agent, root, req.dryRun, opts); err != nil {
			failed = true
			fmt.Fprintf(w, "✗ %s 技能:%v\n", AgentTitle(agent), err)
		}
	}

	if len(selected) == 0 {
		printGenericMCP(w, exe)
	}
	fmt.Fprintln(w, nextSteps())
	if failed {
		return 1
	}
	return 0
}

type setupRequest struct {
	agents map[Agent]bool
	dryRun bool
}

func parseArgs(args []string) (*setupRequest, error) {
	req := &setupRequest{agents: map[Agent]bool{}}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dry-run":
			req.dryRun = true
		case "--agent":
			i++
			if i >= len(args) {
				return nil, fmt.Errorf("--agent 需要 claude 或 codex")
			}
			switch Agent(args[i]) {
			case ClaudeCode, Codex:
				req.agents[Agent(args[i])] = true
			default:
				return nil, fmt.Errorf("--agent 只支持 claude、codex(得 %q)", args[i])
			}
		default:
			return nil, fmt.Errorf("未知参数 %s(可用:--agent claude|codex、--dry-run)", args[i])
		}
	}
	return req, nil
}

func fillDefaults(opts *Options) {
	if opts.LookPath == nil {
		opts.LookPath = func(string) (string, error) {
			return "", os.ErrNotExist
		}
	}
	if opts.Run == nil {
		opts.Run = func(string, ...string) (string, string, error) {
			return "", "", os.ErrNotExist
		}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
}

func currentExe(opts *Options) (string, error) {
	if opts.ExePath == nil {
		return upgrade.CurrentExePath()
	}
	return opts.ExePath()
}

// Detect 返回本机检测到的 agent。导出给 doctor 复用同一套判定口径。
func Detect(opts *Options) map[Agent]bool {
	found := map[Agent]bool{}
	if hasCommand(opts, "claude") || pathExists(opts.ClaudeConfigPath) || pathExists(opts.ClaudeDir) {
		found[ClaudeCode] = true
	}
	if hasCommand(opts, "codex") || pathExists(opts.CodexDir) {
		found[Codex] = true
	}
	return found
}

func hasCommand(opts *Options, name string) bool {
	if opts.LookPath == nil {
		return false
	}
	_, err := opts.LookPath(name)
	return err == nil
}

func pathExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// AgentTitle 返回报告用的 agent 名称。
func AgentTitle(agent Agent) string {
	switch agent {
	case ClaudeCode:
		return "Claude Code"
	case Codex:
		return "Codex"
	}
	return string(agent)
}

func printGenericMCP(w io.Writer, exe string) {
	entry := map[string]any{
		"command": exe,
		"args":    []string{"mcp"},
	}
	b, err := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"mockit": entry}}, "", "  ")
	if err != nil {
		fmt.Fprintf(w, "· 未检测到 Claude Code/Codex,MCP command=%s,args=[mcp]\n", exe)
		return
	}
	fmt.Fprintln(w, "· 未检测到 Claude Code/Codex,可把下面片段加入其他 MCP 客户端:")
	fmt.Fprintln(w, string(b))
}

func nextSteps() string {
	return "接下来:\n1. 完全退出并重新打开 agent\n2. 对它说\"用 mockit 给我出两个登录页方案,让我选\""
}
