package doctor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mockit/internal/config"
	"mockit/internal/lifecycle"
	"mockit/internal/setup"
)

const testSkill = "SKILL 正本"

func testOptions(t *testing.T, dataDir string) (*Options, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	var out bytes.Buffer
	setupOpts := &setup.Options{
		Stdout:           &out,
		ClaudeConfigPath: filepath.Join(home, ".claude.json"),
		ClaudeDir:        filepath.Join(home, ".claude"),
		ClaudeSkillsRoot: filepath.Join(home, ".claude", "skills"),
		CodexDir:         filepath.Join(home, ".codex"),
		CodexSkillsRoot:  filepath.Join(home, ".agents", "skills"),
		SkillMD:          []byte(testSkill),
		ExePath:          func() (string, error) { return "/tmp/mockit", nil },
		LookPath:         func(string) (string, error) { return "", os.ErrNotExist },
		Run:              func(string, ...string) (string, string, error) { return "", "", errors.New("not found") },
	}
	cfg := &config.Config{DataDir: dataDir}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return &Options{
		Stdout:     &out,
		Config:     cfg,
		ConfigPath: filepath.Join(home, ".mockit", "config.json"),
		DataDir:    dataDir,
		Version:    "0.4.0",
		SkillMD:    []byte(testSkill),
		Setup:      setupOpts,
		ExePath:    func() (string, error) { return "/tmp/mockit", nil },
		ProbeLock:  func(string) (*lifecycle.Probe, error) { return &lifecycle.Probe{}, nil },
	}, &out
}

func TestRunHealthyNoAgents(t *testing.T) {
	opts, out := testOptions(t, t.TempDir())
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	for _, want := range []string{"✓ 版本/二进制", "✓ 配置文件:不存在", "✓ 数据目录", "✓ serve 状态:未运行", "· agent"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("输出缺 %q: %s", want, out.String())
		}
	}
}

func TestRunBadConfigAndDataDir(t *testing.T) {
	dir := t.TempDir()
	opts, out := testOptions(t, dir)
	opts.ConfigErr = errors.New("解析 config.json 失败")
	opts.Config = nil
	badData := filepath.Join(dir, "not-dir")
	if err := os.WriteFile(badData, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts.DataDir = badData
	if code := Run(nil, opts); code != 1 {
		t.Fatalf("Run code = %d, want 1; output=%s", code, out.String())
	}
	for _, want := range []string{"✗ 配置文件", "✗ 数据目录"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("输出缺 %q: %s", want, out.String())
		}
	}
}

func TestRunInvalidExternalURL(t *testing.T) {
	opts, out := testOptions(t, t.TempDir())
	opts.Config.ExternalURL = "https://example.com"
	if code := Run(nil, opts); code != 1 {
		t.Fatalf("Run code = %d, want 1; output=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "✗ 配置文件") {
		t.Fatalf("输出 = %s", out.String())
	}
}

func TestRunServeStates(t *testing.T) {
	tests := []struct {
		name     string
		probe    *lifecycle.Probe
		probeErr error
		code     int
		want     string
	}{
		{"运行且版本一致", &lifecycle.Probe{Exists: true, Holdable: false, Alive: true, Version: "0.4.0", Rec: &lifecycle.Lock{Port: 9000}}, nil, 0, "端口 9000"},
		{"运行但版本不一致", &lifecycle.Probe{Exists: true, Holdable: false, Alive: true, Version: "0.3.0", Rec: &lifecycle.Lock{Port: 9000}}, nil, 0, "! serve 状态"},
		{"卡死", &lifecycle.Probe{Exists: true, Holdable: false, Alive: false, Rec: &lifecycle.Lock{Port: 9000}}, nil, 1, "疑似卡死"},
		{"死残骸", &lifecycle.Probe{Exists: true, Holdable: true, Alive: false, PIDAlive: false, Rec: &lifecycle.Lock{Port: 9000}}, nil, 0, "server.lock 残骸"},
		{"探测失败", nil, errors.New("boom"), 1, "✗ serve 状态"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, out := testOptions(t, t.TempDir())
			opts.ProbeLock = func(string) (*lifecycle.Probe, error) { return tt.probe, tt.probeErr }
			if code := Run(nil, opts); code != tt.code {
				t.Fatalf("Run code = %d, want %d; output=%s", code, tt.code, out.String())
			}
			if !strings.Contains(out.String(), tt.want) {
				t.Fatalf("输出缺 %q: %s", tt.want, out.String())
			}
		})
	}
}

func TestRunAgentRegistrationAndSkill(t *testing.T) {
	opts, out := testOptions(t, t.TempDir())
	opts.Setup.LookPath = func(name string) (string, error) {
		if name == "claude" {
			return "/fake/claude", nil
		}
		return "", os.ErrNotExist
	}
	if code := Run(nil, opts); code != 1 {
		t.Fatalf("Run code = %d, want 1; output=%s", code, out.String())
	}
	for _, want := range []string{"✗ Claude Code MCP", "✗ Claude Code 技能"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("输出缺 %q: %s", want, out.String())
		}
	}

	body := `{"mcpServers":{"mockit":{"command":"/tmp/mockit","args":["mcp"]}}}`
	if err := os.WriteFile(opts.Setup.ClaudeConfigPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(opts.Setup.ClaudeSkillsRoot, "mockit", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte(testSkill), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "✓ Claude Code MCP") || !strings.Contains(out.String(), "✓ Claude Code 技能") {
		t.Fatalf("输出 = %s", out.String())
	}
}

func TestRunClaudeBareCommandIsReportedAsNotCurrentBinary(t *testing.T) {
	opts, out := testOptions(t, t.TempDir())
	opts.Setup.LookPath = func(name string) (string, error) {
		if name == "claude" {
			return "/fake/claude", nil
		}
		return "", os.ErrNotExist
	}
	body := `{"mcpServers":{"mockit":{"command":"mockit","args":["mcp"]}}}`
	if err := os.WriteFile(opts.Setup.ClaudeConfigPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 1 {
		t.Fatalf("Run code = %d, want 1; output=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "未指向当前二进制绝对路径") {
		t.Fatalf("输出 = %s", out.String())
	}
}

func TestRunCodexWithoutCommandReadsConfigToml(t *testing.T) {
	opts, out := testOptions(t, t.TempDir())
	if err := os.MkdirAll(opts.Setup.CodexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(opts.Setup.CodexDir, "config.toml")
	if err := os.WriteFile(path, []byte("[mcp_servers.mockit]\ncommand = \"/other\"\nargs = [\"mcp\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Run(nil, opts); code != 1 {
		t.Fatalf("Run code = %d, want 1; output=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "✗ Codex MCP") || !strings.Contains(out.String(), "✗ Codex 技能") {
		t.Fatalf("输出 = %s", out.String())
	}

	if err := os.WriteFile(path, []byte("[mcp_servers.mockit]\ncommand = \"/tmp/mockit\"\nargs = [\"mcp\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(opts.Setup.CodexSkillsRoot, "mockit", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte(testSkill), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "✓ Codex MCP") || !strings.Contains(out.String(), "✓ Codex 技能") {
		t.Fatalf("输出 = %s", out.String())
	}
}

func TestRunAddressesInjection(t *testing.T) {
	opts, out := testOptions(t, t.TempDir())
	opts.Addresses = func() []string { return nil }
	if code := Run(nil, opts); code != 1 {
		t.Fatalf("Run code = %d, want 1; output=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "✗ 可用地址") {
		t.Fatalf("输出 = %s", out.String())
	}

	out.Reset()
	opts.Addresses = func() []string { return []string{"192.0.2.1", "2001:db8::1"} }
	if code := Run(nil, opts); code != 0 {
		t.Fatalf("Run code = %d, want 0; output=%s", code, out.String())
	}
	if !strings.Contains(out.String(), "192.0.2.1, 2001:db8::1") {
		t.Fatalf("输出 = %s", out.String())
	}
}

func TestRunDoesNotLeaveWritableProbe(t *testing.T) {
	dir := t.TempDir()
	opts, _ := testOptions(t, dir)
	if code := Run(nil, opts); code != 0 {
		t.Fatal("Run 应成功")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("doctor 不应留下探针文件: %v", entries)
	}
}

func TestRunRejectsArgs(t *testing.T) {
	opts, out := testOptions(t, t.TempDir())
	if code := Run([]string{"--x"}, opts); code != 2 {
		t.Fatalf("Run code = %d, want 2", code)
	}
	if !strings.Contains(out.String(), "不接受参数") {
		t.Fatalf("输出 = %s", out.String())
	}
}
