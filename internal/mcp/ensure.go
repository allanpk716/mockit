package mcp

// ensure-server:定位或拉起本机 mockit serve(锁分离协议 D17,票 08)。
//
// 流程:读 server.lock → 活持有 ping 通:可用(同版本,或 ADR 0001 下
// 更新的 serve)即复用 / 否则带 token 停旧并等确认退出后才清残骸(停旧
// 失败不清理活持有)→ 冷启动:取 start.lock(超时改锁外轮询等就绪)→
// 复查 → 经中间进程 `serve --detach` 拉起真正 serve(见 detach.go)→
// 按 pid + 实例锁等就绪 → 释放 start.lock。serve 活但 ping 不通 → 报错
// 提示人工处置(F9);超时按 pid 死活分别处理,死时带 spawn.log 的原因。
//
// 错误文本红线:不得携带内部 URL(经 errText 清洗)。

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mockit/internal/config"
	"mockit/internal/lifecycle"
)

// F10 超时常量(包级变量,测试可缩短)。
var (
	// ensureStartLockTimeout 是获取 start.lock 的默认超时。
	ensureStartLockTimeout = 30 * time.Second
	// ensureReadyTimeout 是等实例锁就绪的默认超时(锁外轮询复用同值)。
	ensureReadyTimeout = 30 * time.Second
	// ensureShutdownWait 是停旧后等确认退出的默认超时。
	ensureShutdownWait = 10 * time.Second
	// ensurePollInterval 是就绪/退出确认轮询的间隔。
	ensurePollInterval = 100 * time.Millisecond
)

// f9Hint 是"serve 活但 ping 不通"的统一人工处置提示(F9)。
const f9Hint = "serve 进程存活但 ping 不通,疑似卡死;请人工处置(结束该进程后重试,或手工运行 mockit serve 观察输出)"

// spawnFunc 拉起真正 serve 并返回其 pid;生产实现 defaultSpawnServe
// (经 serve --detach 中间进程),测试注入。serve 是孤儿,由 init 回收,
// mcp 不持有也不 Wait 它——判活只能靠 PIDAlive。
type spawnFunc func() (int, error)

// ensureServer 定位或拉起 serve,返回可用实例的 lock 记录。
func ensureServer(cfg *config.Config, spawn spawnFunc) (*lifecycle.Lock, error) {
	p, err := lifecycle.ProbeLock(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("定位 serve 失败: %w", err)
	}
	if p.Exists && p.LiveHeld() {
		if !p.Alive {
			return nil, errors.New(f9Hint)
		}
		// ADR 0001:只替换比自己旧的 serve;更新的 serve 直接复用。
		if serveUsable(p.Rec.Version) {
			return p.Rec, nil
		}
		if err := stopOldServe(cfg, p); err != nil {
			return nil, err
		}
		return coldStart(cfg, spawn)
	}
	if p.Exists {
		if p.DeadResidue() {
			if err := lifecycle.CleanResidue(cfg.DataDir); err != nil {
				return nil, fmt.Errorf("清理实例锁残骸失败: %w", err)
			}
		} else {
			// Exists 且非活持有非残骸(状态不明,如 ping 通却无人持有):保守拒绝
			return nil, errors.New("实例锁状态不明,请人工处置(可手工运行 mockit serve 观察输出)")
		}
	}
	return coldStart(cfg, spawn)
}

// stopOldServe 停旧并等确认退出,确认后才清残骸;任何失败都不清理活持有。
func stopOldServe(cfg *config.Config, p *lifecycle.Probe) error {
	oldVer := ""
	if p.Rec != nil {
		oldVer = p.Rec.Version
	}
	if err := lifecycle.Shutdown(cfg.DataDir); err != nil {
		return fmt.Errorf("停旧 serve 失败(版本 %s → %s): %v", oldVer, Version, errText(err))
	}
	if err := waitNotLive(cfg.DataDir, ensureShutdownWait); err != nil {
		return fmt.Errorf("停旧 serve 后未确认退出(%v),保留其锁不清理;请人工处置", err)
	}
	// 确认退出:残骸(若有)此时才可清
	p2, err := lifecycle.ProbeLock(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("停旧后复查实例锁失败: %w", err)
	}
	if p2.Exists && p2.DeadResidue() {
		if err := lifecycle.CleanResidue(cfg.DataDir); err != nil {
			return fmt.Errorf("清理停旧残骸失败: %w", err)
		}
	} else if p2.Exists {
		return errors.New("停旧后实例锁仍有持有者或状态不明,不清理;请人工处置")
	}
	return nil
}

// waitNotLive 轮询直到实例锁不再被活持有(文件消失或转残骸)或超时。
func waitNotLive(dataDir string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		p, err := lifecycle.ProbeLock(dataDir)
		if err != nil {
			return err
		}
		if !p.LiveHeld() {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待 %v 超时", timeout)
		}
		time.Sleep(ensurePollInterval)
	}
}

// waitReady 锁外轮询等任一 serve 就绪(活持有+ping 通)。
func waitReady(dataDir string, timeout time.Duration) (*lifecycle.Lock, bool) {
	deadline := time.Now().Add(timeout)
	for {
		p, err := lifecycle.ProbeLock(dataDir)
		if err == nil && p.Exists && p.LiveHeld() && p.Alive && p.Rec != nil {
			return p.Rec, true
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		time.Sleep(ensurePollInterval)
	}
}

// coldStart 拉起临界区:取 start.lock → 复查 → spawn → 等实例锁就绪 → 释放。
func coldStart(cfg *config.Config, spawn spawnFunc) (*lifecycle.Lock, error) {
	sl, err := lifecycle.AcquireStartLock(cfg.DataDir, ensureStartLockTimeout)
	if err != nil {
		// 取锁超时:另一拉起者在临界区,锁外轮询等它把 serve 带起来(F10)。
		if lk, ok := waitReady(cfg.DataDir, ensureReadyTimeout); ok {
			if serveUsable(lk.Version) {
				return lk, nil
			}
			return nil, fmt.Errorf("另一 serve 已就绪但版本不符(%s ≠ %s),请人工处置", lk.Version, Version)
		}
		return nil, fmt.Errorf("拉起 serve 失败: 等待另一拉起者超时(%v)", errText(err))
	}
	defer sl.Release()

	// 临界区内复查(赢家可能已在临界区外把 serve 起好)
	p, err := lifecycle.ProbeLock(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("定位 serve 失败: %w", err)
	}
	if p.Exists {
		switch {
		case p.LiveHeld() && p.Alive && serveUsable(p.Rec.Version):
			return p.Rec, nil
		case p.LiveHeld() && p.Alive:
			if err := stopOldServe(cfg, p); err != nil {
				return nil, err
			}
		case p.LiveHeld():
			return nil, errors.New(f9Hint)
		case p.DeadResidue():
			if err := lifecycle.CleanResidue(cfg.DataDir); err != nil {
				return nil, fmt.Errorf("清理实例锁残骸失败: %w", err)
			}
		default:
			return nil, errors.New("实例锁状态不明,请人工处置")
		}
	}

	pid, err := spawn()
	if err != nil {
		return nil, fmt.Errorf("拉起 serve 失败: %v", errText(err))
	}

	// 等实例锁就绪;超时按 serve pid 死活分别处理。
	deadline := time.Now().Add(ensureReadyTimeout)
	for {
		if !lifecycle.PIDAlive(pid) {
			// 进程死:复查一次——期间若有别的 serve 就绪则复用,否则清残骸报错。
			if lk, ok := waitReady(cfg.DataDir, ensurePollInterval); ok && serveUsable(lk.Version) {
				return lk, nil
			}
			if p2, perr := lifecycle.ProbeLock(cfg.DataDir); perr == nil && p2.DeadResidue() {
				_ = lifecycle.CleanResidue(cfg.DataDir)
			}
			return nil, spawnFailureError(cfg.DataDir)
		}
		p, err := lifecycle.ProbeLock(cfg.DataDir)
		if err == nil && p.Exists && p.LiveHeld() && p.Alive && p.Rec != nil {
			// ADR 0001:自己拉起的 serve 报了更高版本(磁盘二进制已被升级)
			// 也视为可用,不再报"版本异常"。
			if serveUsable(p.Rec.Version) {
				return p.Rec, nil
			}
			return nil, fmt.Errorf("拉起的 serve 版本异常(%s ≠ %s),请人工处置", p.Rec.Version, Version)
		}
		if time.Now().After(deadline) {
			if !lifecycle.PIDAlive(pid) {
				if p2, perr := lifecycle.ProbeLock(cfg.DataDir); perr == nil && p2.DeadResidue() {
					_ = lifecycle.CleanResidue(cfg.DataDir)
				}
				return nil, spawnFailureError(cfg.DataDir)
			}
			return nil, fmt.Errorf("serve 拉起后 %v 内未就绪且进程仍在;%s", ensureReadyTimeout, f9Hint)
		}
		time.Sleep(ensurePollInterval)
	}
}

// currentExe 定位自身可执行文件;包级变量供真实进程测试注入(指向
// go build 出的 mockit,而非测试二进制)。
var currentExe = os.Executable

// ensureSpawnHandshake 是等中间进程交回 serve pid 的期限;正常在毫秒级,
// 超时视为中间进程卡死,杀掉并报错,不让工具调用无限挂起。包级变量供测试缩短。
var ensureSpawnHandshake = 10 * time.Second

// defaultSpawnServe 生产实现:拉起中间进程 `mockit serve --detach`。
// 中间进程继承环境与家目录配置,与本进程解析出同一份 config;它再拉起
// 真正 serve 后随即退出(serve 被 init/launchd 收养)。这里读走中间进程
// stdout 上的 serve pid 并 Wait 回收中间进程,不留僵尸。
func defaultSpawnServe() (int, error) {
	exe, err := currentExe()
	if err != nil {
		return 0, fmt.Errorf("定位自身可执行文件失败: %w", err)
	}
	cmd := exec.Command(exe, "serve", "--detach")
	cmd.SysProcAttr = procAttr()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("创建中间进程 stdout 管道失败: %w", err)
	}
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("启动 serve 拉起进程失败: %w", err)
	}
	// 中间进程打印 pid 后立即退出:读一行即 EOF;先读完再 Wait,避免
	// Wait 关闭管道后读取悬空。整体限期,防中间进程意外卡死拖死工具调用。
	type handshake struct {
		line    string
		readErr error
		waitErr error
	}
	done := make(chan handshake, 1)
	go func() {
		line, readErr := bufio.NewReader(stdout).ReadString('\n')
		waitErr := cmd.Wait() // 中间进程必回收(它活得极短)
		done <- handshake{line, readErr, waitErr}
	}()
	var hs handshake
	select {
	case hs = <-done:
	case <-time.After(ensureSpawnHandshake):
		_ = cmd.Process.Kill()
		return 0, fmt.Errorf("serve 拉起进程 %v 内未交回 pid,已结束它", ensureSpawnHandshake)
	}
	if hs.waitErr != nil {
		if msg := strings.TrimSpace(errBuf.String()); msg != "" {
			return 0, fmt.Errorf("serve 拉起进程退出(%v): %s", errText(hs.waitErr), msg)
		}
		return 0, fmt.Errorf("serve 拉起进程异常退出: %v", errText(hs.waitErr))
	}
	if hs.readErr != nil && hs.readErr != io.EOF && strings.TrimSpace(hs.line) == "" {
		return 0, fmt.Errorf("读 serve pid 失败: %v", hs.readErr)
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(hs.line))
	if perr != nil || pid <= 0 {
		if msg := strings.TrimSpace(errBuf.String()); msg != "" {
			return 0, fmt.Errorf("serve 拉起进程未返回 pid: %s", msg)
		}
		return 0, errors.New("serve 拉起进程未返回 pid")
	}
	return pid, nil
}

// spawnFailureError 汇总“serve 启动中退出”的原因:取 spawn.log 里最后一行
// 有用的报错(真实 serve 的 stderr 由中间进程接进该文件),让配置错误
// 这类可直接修复的信息直达工具输出,而不是只说“启动中退出”。
func spawnFailureError(dataDir string) error {
	if line := lastUsefulLine(filepath.Join(dataDir, "logs", "spawn.log")); line != "" {
		return fmt.Errorf("serve 启动失败: %s", line)
	}
	return errors.New("拉起的 serve 启动中退出(未就绪且未留下报错);可手工运行 mockit serve 查看输出")
}

// lastUsefulLine 从文件尾部找最后一行非空文本(去常见的日志前缀),
// 没有或读不到返回空串。截断到一行,避免把整份日志灌进工具输出。
func lastUsefulLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 64<<10 {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		// serve 自己的日志带 "mockit serve: " 前缀,剥掉后更像一句人话
		line = strings.TrimPrefix(line, "mockit serve: ")
		if len(line) > 300 {
			line = line[:300] + "…"
		}
		return line
	}
	return ""
}
