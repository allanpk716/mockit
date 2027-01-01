package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
