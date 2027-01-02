package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 票 #12 验收:二进制内嵌仓内技能正本,不另存副本(两者不会分叉);
// usage 文案列出 install-skill。CLI 分派是薄转发,不单测。

func TestEmbeddedSkillMatchesRepoOriginal(t *testing.T) {
	disk, err := os.ReadFile("skills/mockit/SKILL.md") // 独立来源:构建后磁盘上的正本
	if err != nil {
		t.Fatalf("读仓内技能正本失败: %v", err)
	}
	if len(skillMD) == 0 {
		t.Fatal("内嵌技能为空:go:embed 未生效或路径指错")
	}
	if string(skillMD) != string(disk) {
		t.Fatal("内嵌技能与仓内正本 skills/mockit/SKILL.md 不一致(出现分叉)")
	}
}

func TestUsageMentionsInstallSkill(t *testing.T) {
	if !strings.Contains(usageText(), "install-skill") {
		t.Fatalf("usage 文案应包含 install-skill: %q", usageText())
	}
}

func TestUsageMentionsUpgradeVersionFlag(t *testing.T) {
	if !strings.Contains(usageText(), "mockit upgrade [--version vX.Y.Z] [--check]") {
		t.Fatalf("usage 文案应包含 upgrade 与其参数: %q", usageText())
	}
}

func TestHelpIsGroupedAndReadable(t *testing.T) {
	got := usageText()
	for _, want := range []string{"第一次使用:", "mockit setup", "mockit doctor", "日常:", "由 agent 自动运行", "示例:", "文档:"} {
		if !strings.Contains(got, want) {
			t.Fatalf("分组帮助缺 %q: %q", want, got)
		}
	}
}

func TestRunHelpVariants(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"-h"}, {"--help"}} {
		if code := run(args); code != 0 {
			t.Fatalf("run(%v) code = %d, want 0", args, code)
		}
	}
}

func TestSubcommandHelpDoesNotExecute(t *testing.T) {
	// 这里若真的分派到 serve/mcp,测试会阻塞或输出握手错误。
	if code := run([]string{"serve", "--help"}); code != 0 {
		t.Fatalf("serve --help code = %d, want 0", code)
	}
	if code := run([]string{"mcp", "-h"}); code != 0 {
		t.Fatalf("mcp -h code = %d, want 0", code)
	}
}

func TestVersionAliases(t *testing.T) {
	for _, arg := range []string{"version", "-v", "--version"} {
		if code := run([]string{arg}); code != 0 {
			t.Fatalf("run(%q) code = %d, want 0", arg, code)
		}
	}
}

func TestValidateServeAndMCPArgs(t *testing.T) {
	if err := validateServeArgs(nil); err != nil {
		t.Fatalf("无参数应可用: %v", err)
	}
	if err := validateServeArgs([]string{"--detach"}); err != nil {
		t.Fatalf("--detach 是预留参数名,应放行: %v", err)
	}
	if err := validateServeArgs([]string{"--foo"}); err == nil {
		t.Fatal("serve 未知参数应报错")
	}
	if err := validateMCPArgs([]string{"--foo"}); err == nil {
		t.Fatal("mcp 未知参数应报错")
	}
}

func TestParseWaitArgs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantID  string
		wantSec int
		wantErr bool
	}{
		{name: "默认超时", args: []string{"ab12cd"}, wantID: "ab12cd", wantSec: 1500},
		{name: "显式超时", args: []string{"ab12cd", "--timeout", "20"}, wantID: "ab12cd", wantSec: 20},
		{name: "等号超时", args: []string{"--timeout=20", "ab12cd"}, wantID: "ab12cd", wantSec: 20},
		{name: "缺 id", args: nil, wantErr: true},
		{name: "两个 id", args: []string{"ab12cd", "ef34gh"}, wantErr: true},
		{name: "未知参数", args: []string{"ab12cd", "--foo"}, wantErr: true},
		{name: "缺超时值", args: []string{"ab12cd", "--timeout"}, wantErr: true},
		{name: "非整数超时", args: []string{"ab12cd", "--timeout", "x"}, wantErr: true},
		{name: "超时过小", args: []string{"ab12cd", "--timeout", "0"}, wantErr: true},
		{name: "超时过大", args: []string{"ab12cd", "--timeout", "86401"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, timeout, err := parseWaitArgs(tt.args)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseWaitArgs(%v) error = %v,wantErr %v", tt.args, err, tt.wantErr)
			}
			if tt.wantErr {
				if err := validateWaitArgs(tt.args); err == nil {
					t.Fatalf("validateWaitArgs(%v) 应报错", tt.args)
				}
				return
			}
			if id != tt.wantID || timeout != time.Duration(tt.wantSec)*time.Second {
				t.Fatalf("parseWaitArgs(%v) = (%q,%v),want (%q,%ds)", tt.args, id, timeout, tt.wantID, tt.wantSec)
			}
		})
	}
}

func TestWaitHelpAndUsage(t *testing.T) {
	for _, args := range [][]string{{"wait", "--help"}, {"help", "wait"}, {"wait", "-h"}} {
		if code := run(args); code != 0 {
			t.Fatalf("run(%v) code = %d, want 0", args, code)
		}
	}
	var b bytes.Buffer
	printSubcommandHelp(&b, "wait")
	for _, want := range []string{
		"用法: mockit wait <id> [--timeout 秒]",
		"--timeout 默认 1500 秒,范围 1~86400",
		"退出码 130",
	} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("wait 子命令帮助缺 %q: %q", want, b.String())
		}
	}
	if !strings.Contains(usageText(), "mockit wait <id> [--timeout 秒]") || !strings.Contains(usageText(), "由 agent 自动运行") {
		t.Fatalf("总帮助应把 wait 放在 agent 自动运行组:\n%s", usageText())
	}
}

func TestRunWaitArgumentErrorUsesCode2(t *testing.T) {
	if code := run([]string{"wait", "--foo"}); code != 2 {
		t.Fatalf("wait 参数错误 code = %d,want 2", code)
	}
}

func TestSkillFrontmatterAllowsWait(t *testing.T) {
	want := "allowed-tools: Bash(mockit wait *), Bash(*/mockit wait *), mcp__mockit__mockit_submit, mcp__mockit__mockit_get_review, mcp__mockit__mockit_list"
	if !bytes.Contains(skillMD, []byte(want)) {
		t.Fatalf("技能 frontmatter 缺 allowed-tools 行,want %q", want)
	}
}

func TestInstallSkillsKeepsClaudePathFirstAndUpdatesExistingCodex(t *testing.T) {
	home := t.TempDir()
	claudeRoot := filepath.Join(home, ".claude", "skills")
	codexRoot := filepath.Join(home, ".agents", "skills")
	codexPath := filepath.Join(codexRoot, "mockit", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexPath, []byte("旧技能"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := installSkills(claudeRoot, codexRoot, []byte("新技能"), &out); code != 0 {
		t.Fatalf("installSkills code = %d", code)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) < 2 || lines[0] != filepath.Join(claudeRoot, "mockit", "SKILL.md") {
		t.Fatalf("标准输出第一行应是 Claude 技能路径: %q", out.String())
	}
	if b, err := os.ReadFile(codexPath); err != nil || string(b) != "新技能" {
		t.Fatalf("已存在的 Codex 技能应更新: %v %q", err, string(b))
	}
}

func TestInstallSkillsDoesNotCreateCodexSkillWhenAbsent(t *testing.T) {
	home := t.TempDir()
	claudeRoot := filepath.Join(home, ".claude", "skills")
	codexRoot := filepath.Join(home, ".agents", "skills")
	var out bytes.Buffer
	if code := installSkills(claudeRoot, codexRoot, []byte("技能"), &out); code != 0 {
		t.Fatalf("installSkills code = %d", code)
	}
	if _, err := os.Stat(filepath.Join(codexRoot, "mockit", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("Codex 技能不存在时不应创建: %v", err)
	}
}
