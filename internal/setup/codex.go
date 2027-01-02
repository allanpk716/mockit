package setup

import (
	"fmt"
	"io"
	"strconv"
	"strings"
)

func setupCodex(exe string, dryRun bool, opts *Options) error {
	if !hasCommand(opts, "codex") {
		if !pathExists(opts.CodexDir) {
			return fmt.Errorf("未检测到 Codex")
		}
		printCodexManual(opts.Stdout, exe)
		printCodexTimeout(opts.Stdout)
		// 只装了 Codex 桌面版 / IDE 插件时没有命令行,给出手动步骤即可,不算失败
		return nil
	}
	printCodexTimeout(opts.Stdout)

	stdout, _, err := opts.Run("codex", "mcp", "get", "mockit")
	if err == nil && CodexOutputCorrect(stdout, exe) {
		fmt.Fprintln(opts.Stdout, "✓ Codex MCP:已配置,跳过")
		return nil
	}
	if err == nil && !dryRun {
		if _, rmStderr, rmErr := opts.Run("codex", "mcp", "remove", "mockit"); rmErr != nil {
			return fmt.Errorf("移除旧配置失败:%v%s", rmErr, commandOutput(rmStderr))
		}
	}
	if dryRun {
		fmt.Fprintf(opts.Stdout, "· Codex MCP:将执行 codex mcp add mockit -- %s mcp\n", exe)
		return nil
	}
	if _, addStderr, addErr := opts.Run("codex", "mcp", "add", "mockit", "--", exe, "mcp"); addErr != nil {
		return fmt.Errorf("codex mcp add 失败:%v%s", addErr, commandOutput(addStderr))
	}
	fmt.Fprintln(opts.Stdout, "✓ Codex MCP:已用官方命令注册")
	return nil
}

func printCodexManual(w io.Writer, exe string) {
	fmt.Fprintln(w, "· Codex MCP:请手工把下面片段加入 ~/.codex/config.toml:")
	fmt.Fprintf(w, "[mcp_servers.mockit]\ncommand = %s\nargs = [\"mcp\"]\n", strconv.Quote(exe))
}

func printCodexTimeout(w io.Writer) {
	fmt.Fprintln(w, "· Codex 建议:[mcp_servers.mockit] 下加 tool_timeout_sec = 660(mockit_get_review 会长时间等待)")
}

// CodexOutputCorrect 判断 `codex mcp get mockit` 或 config.toml 片段是否
// 已指向给定二进制。Codex 输出是 TOML/展示文本而非稳定 API,这里只做
// command 与 args 的保守匹配,不解析整份 TOML。
func CodexOutputCorrect(out, exe string) bool {
	// `codex mcp get` 实际输出是 "command: <路径>" 与 "args: mcp" 两行。
	for _, line := range strings.Split(out, "\n") {
		if cmd, ok := strings.CutPrefix(strings.TrimSpace(line), "command: "); ok {
			return samePath(strings.TrimSpace(cmd), exe) && strings.Contains(out, "args: mcp\n")
		}
	}
	// 读 config.toml 时:Codex 可能用 TOML 基本字符串、字面字符串或 JSON 展示;统一按
	// 路径片段匹配,并接受 Windows 反斜杠被写成斜杠的形式。
	exe = strings.ToLower(exe)
	out = strings.ToLower(out)
	commandOK := strings.Contains(out, exe) || strings.Contains(out, strings.ReplaceAll(exe, `\`, "/"))
	argsOK := strings.Contains(out, "args = [\"mcp\"]") || strings.Contains(out, "args = ['mcp']") || strings.Contains(out, `["mcp"]`)
	return commandOK && argsOK
}
