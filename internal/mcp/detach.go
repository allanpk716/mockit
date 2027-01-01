package mcp

// `mockit serve --detach` 中间进程(serve 脱离 MCP 进程树的第二级拉起)。
//
// 旧做法是 mcp 直接 spawn serve 并 setsid:会话虽独立,父进程仍是 mcp,
// agent 会话结束时宿主按进程树清理会把 serve 一起 SIGTERM。这里改为两级:
// mcp 拉起本中间进程,中间进程再拉起真正的 serve(新会话、stdio 断开、
// stderr 落 spawn.log)后随即退出——serve 被 init/launchd 收养,不再属于
// mcp 的进程树;pid 写到中间进程 stdout 交还 mcp 判活。

import (
	"fmt"
	"os"
	"path/filepath"

	"mockit/internal/config"
)

// detachedServeEnv 与 internal/server 的同名值保持一致(不 import server
// 包避免无谓耦合):中间进程注入它,serve 在写好实例锁后停止写 stderr。
const detachedServeEnv = "MOCKIT_SERVE_DETACHED"

// HasDetachFlag 报告 serve 子命令参数里是否带 --detach。
func HasDetachFlag(args []string) bool {
	for _, a := range args {
		if a == "--detach" {
			return true
		}
	}
	return false
}

// DetachServe 是中间进程主体:拉起真正 serve 后立即返回(退出)。
// 返回值是中间进程退出码;serve 自身的成败由 mcp 侧按 pid + spawn.log 判断。
func DetachServe(cfg *config.Config) int {
	exe, err := currentExe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "mockit serve --detach: 定位自身可执行文件失败:", err)
		return 1
	}
	logDir := filepath.Join(cfg.DataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mockit serve --detach: 创建日志目录失败:", err)
		return 1
	}
	// 每次截断重写:启动失败的原因不被上一次的旧日志淹没
	logFile, err := os.OpenFile(filepath.Join(logDir, "spawn.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mockit serve --detach: 打开 spawn.log 失败:", err)
		return 1
	}
	defer logFile.Close()

	cmd, err := startRealServe(exe, logFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mockit serve --detach: 启动 serve 失败:", err)
		return 1
	}
	// pid 是本中间进程与 mcp 之间唯一的握手信息;stdout 只写这一行。
	fmt.Println(cmd.Process.Pid)
	return 0
}
