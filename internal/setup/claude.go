package setup

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"mockit/internal/upgrade"
)

func setupClaude(exe string, dryRun bool, opts *Options) error {
	if hasCommand(opts, "claude") {
		return registerClaudeCommand(exe, dryRun, opts)
	}
	if !pathExists(opts.ClaudeConfigPath) && !pathExists(opts.ClaudeDir) {
		return fmt.Errorf("未检测到 Claude Code")
	}
	if pathExists(opts.ClaudeConfigPath) && !validJSONFile(opts.ClaudeConfigPath) {
		return fmt.Errorf("%s 不是合法 JSON,未做任何修改", opts.ClaudeConfigPath)
	}
	if ClaudeMCPConfigured(opts.ClaudeConfigPath, exe) {
		fmt.Fprintf(opts.Stdout, "✓ Claude Code MCP:已配置,跳过(%s)\n", opts.ClaudeConfigPath)
		return nil
	}
	return mergeClaudeConfig(exe, dryRun, opts)
}

func registerClaudeCommand(exe string, dryRun bool, opts *Options) error {
	if pathExists(opts.ClaudeConfigPath) && !validJSONFile(opts.ClaudeConfigPath) {
		return fmt.Errorf("%s 不是合法 JSON,未执行 claude 命令", opts.ClaudeConfigPath)
	}
	if ClaudeMCPConfigured(opts.ClaudeConfigPath, exe) {
		fmt.Fprintf(opts.Stdout, "✓ Claude Code MCP:已配置,跳过(%s)\n", opts.ClaudeConfigPath)
		return nil
	}
	if claudeHasMockitKey(opts.ClaudeConfigPath) {
		old := readClaudeMCPRaw(opts.ClaudeConfigPath)
		fmt.Fprintf(opts.Stdout, "· Claude Code MCP:旧值为 %s\n", old)
	}
	if dryRun {
		if claudeHasMockitKey(opts.ClaudeConfigPath) {
			fmt.Fprintf(opts.Stdout, "· Claude Code MCP:将先移除再执行 claude mcp add --scope user mockit -- %s mcp\n", exe)
		} else {
			fmt.Fprintf(opts.Stdout, "· Claude Code MCP:将执行 claude mcp add --scope user mockit -- %s mcp\n", exe)
		}
		return nil
	}
	if claudeHasMockitKey(opts.ClaudeConfigPath) {
		if _, stderr, err := opts.Run("claude", "mcp", "remove", "--scope", "user", "mockit"); err != nil {
			return fmt.Errorf("移除旧配置失败:%v%s", err, commandOutput(stderr))
		}
	}
	if _, stderr, err := opts.Run("claude", "mcp", "add", "--scope", "user", "mockit", "--", exe, "mcp"); err != nil {
		return fmt.Errorf("claude mcp add 失败:%v%s", err, commandOutput(stderr))
	}
	fmt.Fprintln(opts.Stdout, "✓ Claude Code MCP:已用官方命令注册")
	return nil
}

func mergeClaudeConfig(exe string, dryRun bool, opts *Options) error {
	if dryRun {
		fmt.Fprintf(opts.Stdout, "· Claude Code MCP:将合并 %s 的 mcpServers.mockit(command=%s,args=[mcp])\n", opts.ClaudeConfigPath, exe)
		return nil
	}
	if err := writeClaudeConfig(opts.ClaudeConfigPath, exe, opts.Now()); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "✓ Claude Code MCP:已合并 %s\n", opts.ClaudeConfigPath)
	return nil
}

// writeClaudeConfig 结构化合并用户级 Claude JSON:顶层用 RawMessage,
// 未涉及的键原样保留,数字不经 float64,避免大整数失真。写前备份,
// 同目录临时文件 + rename 原子替换;软链先解析到目标再写目标。
func writeClaudeConfig(path, exe string, now time.Time) error {
	target := path
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("解析 %s 软链失败:%w", path, err)
		}
		target = resolved
	}

	original, err := os.ReadFile(target)
	originalExists := err == nil
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("读取 %s 失败:%w", target, err)
	}
	top := map[string]json.RawMessage{}
	if originalExists {
		if err := json.Unmarshal(original, &top); err != nil {
			return fmt.Errorf("%s 不是合法 JSON,未做任何修改:%w", target, err)
		}
		if top == nil {
			return fmt.Errorf("%s 不是 JSON 对象,未做任何修改", target)
		}
	}

	servers := map[string]json.RawMessage{}
	if raw, ok := top["mcpServers"]; ok {
		if strings.TrimSpace(string(raw)) == "null" {
			return fmt.Errorf("%s 的 mcpServers 不是 JSON 对象,未做任何修改", target)
		}
		if err := json.Unmarshal(raw, &servers); err != nil {
			return fmt.Errorf("%s 的 mcpServers 不是 JSON 对象,未做任何修改:%w", target, err)
		}
	}
	entry, err := json.Marshal(struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}{Command: exe, Args: []string{"mcp"}})
	if err != nil {
		return fmt.Errorf("构造 MCP 条目失败:%w", err)
	}
	servers["mockit"] = entry
	serversRaw, err := json.Marshal(servers)
	if err != nil {
		return fmt.Errorf("序列化 mcpServers 失败:%w", err)
	}
	top["mcpServers"] = serversRaw
	updated, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化 %s 失败:%w", target, err)
	}
	updated = append(updated, '\n')

	mode := os.FileMode(0o644)
	if originalExists {
		if fi, err := os.Stat(target); err == nil {
			mode = fi.Mode().Perm()
		}
		if err := backupFile(target, original, mode, now); err != nil {
			return err
		}
	}
	if err := atomicWrite(target, updated, mode); err != nil {
		return err
	}
	return nil
}

func backupFile(path string, content []byte, mode os.FileMode, now time.Time) error {
	backup := path + ".bak-" + now.UTC().Format("20060102-150405.000000000")
	if err := os.WriteFile(backup, content, mode); err != nil {
		return fmt.Errorf("写备份 %s 失败:%w", backup, err)
	}
	return nil
}

func atomicWrite(path string, content []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建 %s 失败:%w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".claude.json-*")
	if err != nil {
		return fmt.Errorf("创建 %s 同目录临时文件失败:%w", dir, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("设置临时文件权限失败:%w", err)
	}
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return fmt.Errorf("写临时文件失败:%w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("同步临时文件失败:%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败:%w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("原子替换 %s 失败:%w", path, err)
	}
	return nil
}

func readClaudeMCPRaw(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "<读不到>"
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return string(b)
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(top["mcpServers"], &servers); err != nil {
		return string(top["mcpServers"])
	}
	if raw := servers["mockit"]; len(raw) > 0 {
		return string(raw)
	}
	return "<缺失>"
}

// ClaudeMCPConfigured 判断 Claude 配置是否已经指向当前二进制绝对路径。
// upgrade.CheckMCPConfig 兼容裸命令 mockit;setup 的目标是不依赖 PATH,
// 所以在它判为 ok 后还要求 command 与当前路径一致。
func ClaudeMCPConfigured(path, exe string) bool {
	if upgrade.CheckMCPConfig(path, exe).State != upgrade.MCPOk {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var top struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &top); err != nil {
		return false
	}
	entry, ok := top.MCPServers["mockit"]
	return ok && samePath(entry.Command, exe)
}

func claudeHasMockitKey(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return false
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(top["mcpServers"], &servers); err != nil {
		return false
	}
	_, ok := servers["mockit"]
	return ok
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func commandOutput(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return ";" + s
}

func validJSONFile(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && json.Valid(b)
}
