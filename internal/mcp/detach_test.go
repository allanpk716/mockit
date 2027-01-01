package mcp

// serve 启动失败时的报错要带上 spawn.log 里的具体原因,
// 不再只说“启动中退出”。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpawnFailureErrorIncludesLogReason(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 真实 serve 的 stderr 会带 “mockit serve: ” 前缀与时间戳行
	content := "2027/01/01 12:00:00 mockit 2027/01/01 12:00:00 日志先行\n" +
		"mockit serve: 配置错误: config: external_url 不能带 scheme,只填域名或 IP(得 \"http://host\")\n"
	if err := os.WriteFile(filepath.Join(logDir, "spawn.log"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	err := spawnFailureError(dir)
	if err == nil {
		t.Fatal("应报错")
	}
	got := err.Error()
	for _, want := range []string{"serve 启动失败", "配置错误", "external_url 不能带 scheme"} {
		if !strings.Contains(got, want) {
			t.Fatalf("错误缺 %q:\n%s", want, got)
		}
	}
	// 日志前缀剥掉,输出更像一句人话;只取最后一行,不整份灌进工具输出
	if strings.Contains(got, "mockit serve: ") || strings.Contains(got, "日志先行") {
		t.Fatalf("错误应剥掉前缀且只取最后一行:\n%s", got)
	}
}

func TestSpawnFailureErrorWithoutLog(t *testing.T) {
	err := spawnFailureError(t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "启动中退出") {
		t.Fatalf("无日志应回退到启动中退出文案: %v", err)
	}
}
