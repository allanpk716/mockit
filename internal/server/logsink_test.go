package server

import (
	"bytes"
	"strings"
	"testing"
)

// 票 18:serve 日志出口要能「就绪后关 stderr」——手动终端运行照写,
// MCP 拉起的实例在写好实例锁后只写 serve.log,spawn.log 不再收请求日志。
func TestServeLogSinkSwitchesStderr(t *testing.T) {
	var stderr, file bytes.Buffer
	sink := newServeLogSink(&stderr, &file)

	if _, err := sink.Write([]byte("before\n")); err != nil {
		t.Fatalf("写日志失败: %v", err)
	}
	sink.QuietStderr()
	if _, err := sink.Write([]byte("after\n")); err != nil {
		t.Fatalf("写日志失败: %v", err)
	}

	if got := stderr.String(); got != "before\n" {
		t.Fatalf("关 stderr 后不应再写,得 %q", got)
	}
	if got := file.String(); got != "before\nafter\n" {
		t.Fatalf("serve.log 应恒写,得 %q", got)
	}
}

func TestDetachedServeEnvFlag(t *testing.T) {
	t.Setenv(detachedServeEnv, "1")
	if !detachedServe() {
		t.Fatal("标记为 1 时应视为 MCP 拉起")
	}
	t.Setenv(detachedServeEnv, "")
	if detachedServe() {
		t.Fatal("未标记时不应视为 MCP 拉起(手动终端运行)")
	}
	if strings.ToUpper(detachedServeEnv) != detachedServeEnv || strings.Contains(detachedServeEnv, " ") {
		t.Fatalf("环境变量名应保持稳定形态: %q", detachedServeEnv)
	}
}
