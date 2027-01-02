package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testSkill = "SKILL 正本"

type fakeRunner struct {
	calls    [][2]string
	respones map[string]string
}

func (r *fakeRunner) run(name string, args ...string) (string, string, error) {
	key := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, [2]string{name, strings.Join(args, " ")})
	if out, ok := r.respones[key]; ok {
		return out, "", nil
	}
	return "", "not found", errors.New("not found")
}

func testOptions(t *testing.T) (*Options, *bytes.Buffer, *fakeRunner) {
	t.Helper()
	home := t.TempDir()
	var out bytes.Buffer
	runner := &fakeRunner{respones: map[string]string{}}
	// get 默认失败表示未配置;写命令默认成功,具体用例再覆盖输出。
	for _, key := range []string{
		"claude mcp remove --scope user mockit",
		"claude mcp add --scope user mockit -- /tmp/mockit mcp",
		"codex mcp add mockit -- /tmp/mockit mcp",
	} {
		runner.respones[key] = ""
	}
	opts := &Options{
		Stdout:           &out,
		ClaudeConfigPath: filepath.Join(home, ".claude.json"),
		ClaudeDir:        filepath.Join(home, ".claude"),
		ClaudeSkillsRoot: filepath.Join(home, ".claude", "skills"),
		CodexDir:         filepath.Join(home, ".codex"),
		CodexSkillsRoot:  filepath.Join(home, ".agents", "skills"),
		SkillMD:          []byte(testSkill),
		ExePath:          func() (string, error) { return "/tmp/mockit", nil },
		LookPath:         func(string) (string, error) { return "", os.ErrNotExist },
		Run:              runner.run,
		Now:              func() time.Time { return time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC) },
	}
	return opts, &out, runner
}

func TestRunNoAgentsPrintsGenericMCPAndWritesNothing(t *testing.T) {
	opts, out, runner := testOptions(t)
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	if len(runner.calls) != 0 {
		t.Fatalf("不应调用外部命令, got %v", runner.calls)
	}
	if pathExists(opts.ClaudeConfigPath) || pathExists(opts.ClaudeSkillsRoot) || pathExists(opts.CodexSkillsRoot) {
		t.Fatal("未检测到 agent 时不应写任何用户级文件")
	}
	if !strings.Contains(out.String(), "未检测到") || !strings.Contains(out.String(), `"command": "/tmp/mockit"`) {
		t.Fatalf("输出应包含通用 MCP 片段: %s", out.String())
	}
}

func TestRunClaudeWithoutCommandMergesConfigAndSkill(t *testing.T) {
	opts, out, _ := testOptions(t)
	if err := os.MkdirAll(opts.ClaudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	assertClaudeConfig(t, opts.ClaudeConfigPath, "/tmp/mockit")
	if b, err := os.ReadFile(filepath.Join(opts.ClaudeSkillsRoot, "mockit", "SKILL.md")); err != nil || string(b) != testSkill {
		t.Fatalf("Claude 技能未写入: %v %q", err, string(b))
	}

	out.Reset()
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("重复运行 code = %d, want 0; output=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "已配置") {
		t.Fatalf("重复运行应显示已配置: %s", out.String())
	}
	matches, _ := filepath.Glob(opts.ClaudeConfigPath + ".bak-*")
	if len(matches) != 0 {
		t.Fatalf("新建配置本无原文件,不应写备份;重复运行也不应新增, got %v", matches)
	}
}

func TestRunClaudeBareCommandIsUpgradedToAbsolutePath(t *testing.T) {
	opts, _, _ := testOptions(t)
	if err := os.MkdirAll(opts.ClaudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"mcpServers":{"mockit":{"command":"mockit","args":["mcp"]}}}`
	if err := os.WriteFile(opts.ClaudeConfigPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatal("裸 command 应更新为绝对路径")
	}
	assertClaudeConfig(t, opts.ClaudeConfigPath, "/tmp/mockit")
}

func TestRunClaudeCommandUsesOfficialCommandAndPrintsOldValue(t *testing.T) {
	opts, out, runner := testOptions(t)
	opts.LookPath = func(name string) (string, error) {
		if name == "claude" {
			return "/fake/claude", nil
		}
		return "", os.ErrNotExist
	}
	old := `{"mcpServers":{"mockit":{"command":"/old/mockit","args":["mcp"],"env":{"A":true}}}}`
	if err := os.WriteFile(opts.ClaudeConfigPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	want := [][2]string{
		{"claude", "mcp remove --scope user mockit"},
		{"claude", "mcp add --scope user mockit -- /tmp/mockit mcp"},
	}
	if len(runner.calls) != len(want) {
		t.Fatalf("命令序列 = %v, want %v", runner.calls, want)
	}
	for i, c := range want {
		if runner.calls[i] != c {
			t.Fatalf("命令序列 = %v, want %v", runner.calls, want)
		}
	}
	if !strings.Contains(out.String(), `/old/mockit`) {
		t.Fatalf("应打印旧值: %s", out.String())
	}
}

func TestRunClaudeCommandAlreadyConfiguredSkips(t *testing.T) {
	opts, out, runner := testOptions(t)
	opts.LookPath = func(name string) (string, error) {
		if name == "claude" {
			return "/fake/claude", nil
		}
		return "", os.ErrNotExist
	}
	body := `{"mcpServers":{"mockit":{"command":"/tmp/mockit","args":["mcp"]}}}`
	if err := os.WriteFile(opts.ClaudeConfigPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(upgradeSkillPath(opts.ClaudeSkillsRoot)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upgradeSkillPath(opts.ClaudeSkillsRoot), []byte(testSkill), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	if len(runner.calls) != 0 {
		t.Fatalf("已配置时不应执行命令, got %v", runner.calls)
	}
}

func TestRunCodexCommandRegistersAndIsIdempotent(t *testing.T) {
	opts, out, runner := testOptions(t)
	opts.LookPath = func(name string) (string, error) {
		if name == "codex" {
			return "/fake/codex", nil
		}
		return "", os.ErrNotExist
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	if len(runner.calls) != 2 || runner.calls[0][1] != "mcp get mockit" || runner.calls[1][1] != "mcp add mockit -- /tmp/mockit mcp" {
		t.Fatalf("Codex 命令序列 = %v", runner.calls)
	}

	runner.calls = nil
	runner.respones["codex mcp get mockit"] = fmt.Sprintf("[mcp_servers.mockit]\ncommand = %q\nargs = [\"mcp\"]\n", "/tmp/mockit")
	out.Reset()
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("重复运行 code = %d, want 0; output=%s", code, out.String())
	}
	if len(runner.calls) != 1 {
		t.Fatalf("已配置时只应 get, got %v", runner.calls)
	}
	if !strings.Contains(out.String(), "已配置") {
		t.Fatalf("重复运行应显示已配置: %s", out.String())
	}
}

func TestRunCodexWithoutCommandPrintsManual(t *testing.T) {
	opts, out, _ := testOptions(t)
	if err := os.MkdirAll(opts.CodexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	for _, want := range []string{"~/.codex/config.toml", "[mcp_servers.mockit]", "tool_timeout_sec = 660"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("输出缺 %q: %s", want, out.String())
		}
	}
	if b, err := os.ReadFile(filepath.Join(opts.CodexSkillsRoot, "mockit", "SKILL.md")); err != nil || string(b) != testSkill {
		t.Fatalf("Codex 技能应照常写入: %v %q", err, string(b))
	}
}

func TestRunBadClaudeJSONChangesNothing(t *testing.T) {
	opts, out, _ := testOptions(t)
	if err := os.MkdirAll(opts.ClaudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	before := []byte("{not json")
	if err := os.WriteFile(opts.ClaudeConfigPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 1 {
		t.Fatalf("Run code = %d, want 1; output=%s", code, out.String())
	}
	after, err := os.ReadFile(opts.ClaudeConfigPath)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("坏 JSON 必须一个字节都不改: %v %q", err, string(after))
	}
	if _, err := os.Stat(opts.ClaudeConfigPath + ".bak-20270101-120000.000000000"); !os.IsNotExist(err) {
		t.Fatalf("失败前不应留备份: %v", err)
	}
}

func TestRunPreservesLargeNumbersAndUnknownKeys(t *testing.T) {
	opts, _, _ := testOptions(t)
	if err := os.MkdirAll(opts.ClaudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	before := []byte(`{"num":9007199254740993,"nested":{"keep":[1,2,3],"text":"原样"},"mcpServers":{"other":{"command":"x"}}}`)
	if err := os.WriteFile(opts.ClaudeConfigPath, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatal("合并应成功")
	}
	b, err := os.ReadFile(opts.ClaudeConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	if string(top["num"]) != "9007199254740993" {
		t.Fatalf("大整数失真: %s", top["num"])
	}
	var nested map[string]json.RawMessage
	if err := json.Unmarshal(top["nested"], &nested); err != nil {
		t.Fatal(err)
	}
	var keep []int
	var text string
	if err := json.Unmarshal(nested["keep"], &keep); err != nil || len(keep) != 3 {
		t.Fatalf("keep 语义改变: %s", nested["keep"])
	}
	if err := json.Unmarshal(nested["text"], &text); err != nil || text != "原样" {
		t.Fatalf("未知键语义改变: %s", top["nested"])
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(top["mcpServers"], &servers); err != nil {
		t.Fatal(err)
	}
	var other struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(servers["other"], &other); err != nil || other.Command != "x" {
		t.Fatalf("其他 MCP 条目被改: %s", servers["other"])
	}
	assertClaudeConfig(t, opts.ClaudeConfigPath, "/tmp/mockit")
}

func TestRunClaudeConfigSymlinkWritesTargetAndKeepsLink(t *testing.T) {
	opts, _, _ := testOptions(t)
	dir := filepath.Dir(opts.ClaudeConfigPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "real-claude.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, opts.ClaudeConfigPath); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatal("软链配置应写入目标")
	}
	assertClaudeConfig(t, target, "/tmp/mockit")
	if fi, err := os.Lstat(opts.ClaudeConfigPath); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("软链本身应保留: %v", err)
	}
}

func TestRunDryRunWritesNothing(t *testing.T) {
	opts, out, runner := testOptions(t)
	if err := os.MkdirAll(opts.ClaudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(opts.CodexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	opts.LookPath = func(string) (string, error) { return "/fake", nil }
	if code := Run([]string{"--dry-run"}, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	for _, call := range runner.calls {
		if strings.Contains(call[1], " add ") || strings.Contains(call[1], " remove ") {
			t.Fatalf("dry-run 不得执行写命令, got %v", runner.calls)
		}
	}
	if pathExists(opts.ClaudeConfigPath) || pathExists(opts.ClaudeSkillsRoot) || pathExists(opts.CodexSkillsRoot) {
		t.Fatal("dry-run 不得写任何文件")
	}
}

func TestRunSameSkillSymlinkOnlyWritesOnce(t *testing.T) {
	opts, _, _ := testOptions(t)
	if err := os.MkdirAll(opts.ClaudeSkillsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(opts.CodexSkillsRoot), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(opts.ClaudeSkillsRoot, opts.CodexSkillsRoot); err != nil {
		t.Fatal(err)
	}
	opts.LookPath = func(name string) (string, error) {
		if name == "claude" || name == "codex" {
			return "/fake/" + name, nil
		}
		return "", os.ErrNotExist
	}
	if code := Run(nil, opts); code != 0 {
		t.Fatal("同一技能软链应成功")
	}
	path := filepath.Join(opts.ClaudeSkillsRoot, "mockit", "SKILL.md")
	b, err := os.ReadFile(path)
	if err != nil || string(b) != testSkill {
		t.Fatalf("技能未写入: %v %q", err, string(b))
	}
	same, err := filepath.EvalSymlinks(filepath.Join(opts.CodexSkillsRoot, "mockit", "SKILL.md"))
	realPath, rerr := filepath.EvalSymlinks(path)
	if err != nil || rerr != nil || !sameSkillPath(same, realPath) {
		t.Fatalf("Codex 软链应指向同一文件: %v %s", err, same)
	}
}

func TestRunForcedAgentNotDetectedWritesNothing(t *testing.T) {
	opts, out, _ := testOptions(t)
	if code := Run([]string{"--agent", "claude"}, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	if pathExists(opts.ClaudeConfigPath) || pathExists(opts.ClaudeSkillsRoot) {
		t.Fatal("未检测到的强制 agent 不应写文件")
	}
}

func TestRunInvalidArgs(t *testing.T) {
	opts, out, _ := testOptions(t)
	if code := Run([]string{"--agent", "cursor"}, opts); code != 2 {
		t.Fatalf("Run code = %d, want 2", code)
	}
	if !strings.Contains(out.String(), "只支持 claude、codex") {
		t.Fatalf("错误输出 = %s", out.String())
	}
}

func assertClaudeConfig(t *testing.T, path, exe string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Num        json.RawMessage            `json:"num"`
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	if err := json.Unmarshal(cfg.MCPServers["mockit"], &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Command != exe || len(entry.Args) != 1 || entry.Args[0] != "mcp" {
		t.Fatalf("mockit MCP 条目不对: %+v", entry)
	}
}

func upgradeSkillPath(root string) string {
	return filepath.Join(root, "mockit", "SKILL.md")
}

// 取自 codex-cli 0.177.4 `codex mcp get mockit` 的真实输出。
func TestCodexOutputCorrectRealCLIOutput(t *testing.T) {
	out := "mockit\n  enabled: true\n  transport: stdio\n  command: /x/y/mockit\n  args: mcp\n  cwd: -\n  env: -\n"
	if !CodexOutputCorrect(out, "/x/y/mockit") {
		t.Fatal("真实输出应判为已配置")
	}
	if CodexOutputCorrect(out, "/x/y/mock") || CodexOutputCorrect(out, "/other/mockit") {
		t.Fatal("指向别处时不应判为已配置")
	}
}
