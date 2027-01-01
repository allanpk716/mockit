//go:build !windows

package mcp

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// procAttr 返回中间进程(serve --detach)的进程属性:POSIX 侧 setsid
// 脱离会话,避免终端 Ctrl+C 之类牵连拉起临界区。
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// startRealServe 由中间进程拉起真正的 serve:新会话、stdin/stdout 断开
// (读/写 null 设备)、stderr 落 spawn.log。中间进程随即退出,本进程被
// init/launchd 收养,父链不再挂在 MCP 上。
func startRealServe(exe string, stderr *os.File) (*exec.Cmd, error) {
	cmd := exec.Command(exe, "serve")
	// 标记 MCP 拉起:serve 就绪(实例锁写好)后停止写 stderr,spawn.log
	// 只收启动阶段/失败原因,不再收请求日志;手动终端运行不带此变量。
	cmd.Env = append(os.Environ(), detachedServeEnv+"=1")
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 serve 进程失败: %w", err)
	}
	return cmd, nil
}
