package setup

import (
	"path/filepath"

	"mockit/internal/upgrade"
)

// AgentSkillPath 返回 agent 对应的用户级技能文件路径。
func AgentSkillPath(agent Agent, opts *Options) string {
	if opts == nil {
		return ""
	}
	root := opts.ClaudeSkillsRoot
	if agent == Codex {
		root = opts.CodexSkillsRoot
	}
	return upgrade.SkillPath(root)
}

// CodexDirConfigPath 返回 Codex 用户级 config.toml 路径。
func CodexDirConfigPath(opts *Options) string {
	if opts == nil {
		return ""
	}
	return filepath.Join(opts.CodexDir, "config.toml")
}
