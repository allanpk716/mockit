//go:build windows

package mcp

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// procAttr 返回中间进程(serve --detach)的进程属性。
// 零闪窗铁律:Windows 下任何被无控制台宿主拉起的 console 程序必须
// HideWindow,否则用户桌面闪黑窗(两次事故级红线)。
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}

// startRealServe 由中间进程拉起真正的 serve:stdin/stdout 断开、stderr 落
// spawn.log。中间进程退出后 Windows 不存在“收养”概念,子进程照常存活;
// 若宿主把 MCP 放进 kill-on-close 的 job,则尽量 CREATE_BREAKAWAY_FROM_JOB
// 逃出去——被拒绝(job 不允许 breakaway)时退回不带该标志重试。
func startRealServe(exe string, stderr *os.File) (*exec.Cmd, error) {
	spawn := func(breakaway bool) (*exec.Cmd, error) {
		cmd := exec.Command(exe, "serve")
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = stderr
		var flags uint32
		if breakaway {
			flags = windows.CREATE_BREAKAWAY_FROM_JOB
		}
		// HideWindow 恒开(零闪窗铁律),与是否 breakaway 无关
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: flags}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return cmd, nil
	}
	cmd, err := spawn(true)
	if err == nil {
		return cmd, nil
	}
	if cmd2, err2 := spawn(false); err2 == nil {
		return cmd2, nil
	}
	return nil, fmt.Errorf("启动 serve 进程失败(含去掉 CREATE_BREAKAWAY_FROM_JOB 重试): %w", err)
}
