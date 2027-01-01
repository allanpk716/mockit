//go:build !windows

package mcp

// 真实进程验证两级拉起(serve --detach):
//
//  1. 编译真实 mockit 二进制,由“假 mcp”子进程(重跑本测试二进制的
//     helper)按生产路径 defaultSpawnServe 拉起 serve;
//  2. 断言 serve 的 ppid 不是假 mcp 的 pid(中间进程已退出,serve 被收养);
//  3. 对假 mcp 及其当时的全部后代发 SIGTERM,serve 仍 ping 得通——
//     复现“agent 会话结束宿主清进程树”的场景;
//  4. 收尾经 /shutdown 关掉 serve,不留进程、不碰 8321 端口。

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"mockit/internal/config"
	"mockit/internal/lifecycle"
)

// moduleRoot 从测试工作目录向上找 go.mod,定位仓库根。
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("未找到 go.mod,无法定位仓库根")
		}
		dir = parent
	}
}

// buildMockit 编译真实二进制到临时目录,返回路径。
func buildMockit(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "mockit")
	cmd := exec.Command("go", "build", "-o", exe, ".")
	cmd.Dir = moduleRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build 失败: %v\n%s", err, out)
	}
	return exe
}

// freePort18k 在 18000~18999 找一个空闲端口(不占用验收规定的 8321)。
func freePort18k(t *testing.T) int {
	t.Helper()
	for p := 18000; p <= 18999; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			ln.Close()
			return p
		}
	}
	t.Fatal("18000~18999 无空闲端口")
	return 0
}

// psPPid 取进程父 pid(POSIX 通用,macOS 无 /proc)。
func psPPid(t *testing.T, pid int) int {
	t.Helper()
	out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		t.Fatalf("ps 查父 pid 失败(%d): %v", pid, err)
	}
	ppid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("ps 输出不是数字(%q): %v", out, err)
	}
	return ppid
}

// descendants 收集 root 及其当时的全部后代 pid(按 ps 的父子表)。
func descendants(t *testing.T, root int) []int {
	t.Helper()
	out, err := exec.Command("ps", "-axo", "pid=,ppid=").Output()
	if err != nil {
		t.Fatalf("ps 列进程失败: %v", err)
	}
	parent := map[int]int{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		parent[pid] = ppid
	}
	var out2 []int
	seen := map[int]bool{}
	var visit func(pid int)
	visit = func(pid int) {
		if seen[pid] {
			return
		}
		seen[pid] = true
		out2 = append(out2, pid)
		for pid2, ppid := range parent {
			if ppid == pid {
				visit(pid2)
			}
		}
	}
	visit(root)
	return out2
}

// killTree 对一组 pid 发 SIGTERM(已退出者忽略)。
func killTree(pids []int) {
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
}

// waitPIDGone 轮询等 pid 消失。
func waitPIDGone(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if !lifecycle.PIDAlive(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitLockReady 轮询等实例锁可读。
func waitLockReady(t *testing.T, dataDir string, timeout time.Duration) *lifecycle.Lock {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		lk, err := lifecycle.ReadLock(dataDir)
		if err == nil {
			return lk
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve 未在 %v 内写实例锁: %v", timeout, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestServeDetachedFromMCPProcessTree(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过真实进程测试")
	}
	exe := buildMockit(t)
	home := t.TempDir()
	dataDir := filepath.Join(home, ".mockit")
	port := freePort18k(t)

	// 假 mcp:重跑本测试二进制,只执行 helper 分支
	helper := exec.Command(os.Args[0], "-test.run=^TestFakeMCPProcess$", "-test.timeout=60s")
	helper.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"MOCKIT_DATA_DIR=" + dataDir,
		"MOCKIT_PORT=" + strconv.Itoa(port),
		"MOCKIT_TEST_FAKE_MCP=1",
		"MOCKIT_TEST_EXE=" + exe,
	}
	stdout, err := helper.StdoutPipe()
	if err != nil {
		t.Fatalf("helper stdout 管道: %v", err)
	}
	var helperErr strings.Builder
	helper.Stderr = &helperErr
	if err := helper.Start(); err != nil {
		t.Fatalf("启动假 mcp 失败: %v", err)
	}
	helperPID := helper.Process.Pid

	// 读 helper 打印的 serve pid(一行),再等 serve 就绪
	pidLine, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil && err != io.EOF {
		t.Fatalf("读 serve pid 失败: %v(helper stderr: %s)", err, helperErr.String())
	}
	servePID, err := strconv.Atoi(strings.TrimSpace(pidLine))
	if err != nil || servePID <= 0 {
		t.Fatalf("假 mcp 未返回合法 serve pid(%q): %v(helper stderr: %s)", pidLine, err, helperErr.String())
	}
	lk := waitLockReady(t, dataDir, 20*time.Second)

	// 断言 1:serve 的父进程不是假 mcp(中间进程已退出,serve 被收养)
	if ppid := psPPid(t, servePID); ppid == helperPID || ppid == os.Getpid() {
		t.Fatalf("serve(pid %d) 的 ppid=%d 仍在 mcp 进程树内(helper=%d test=%d)",
			servePID, ppid, helperPID, os.Getpid())
	}

	// 收尾:先按 lock 的 token 走优雅 shutdown,兜底 SIGTERM/SIGKILL
	t.Cleanup(func() {
		_ = lifecycle.Shutdown(dataDir)
		if !waitPIDGone(servePID, 5*time.Second) {
			_ = syscall.Kill(servePID, syscall.SIGTERM)
			if !waitPIDGone(servePID, 5*time.Second) {
				_ = syscall.Kill(servePID, syscall.SIGKILL)
			}
		}
		_ = helper.Process.Kill()
	})

	// 断言 2:对假 mcp 及其当时的全部后代发 SIGTERM,serve 仍 ping 得通。
	// (中间进程已退出,serve 不在后代集合里——这正是两级拉起的意义。)
	tree := descendants(t, helperPID)
	for _, pid := range tree {
		if pid == servePID {
			t.Fatalf("serve(%d) 仍在假 mcp(%d) 的后代集合里: %v", servePID, helperPID, tree)
		}
	}
	killTree(tree)
	if err := helper.Wait(); err != nil {
		t.Fatalf("假 mcp 退出异常: %v(stderr: %s)", err, helperErr.String())
	}
	time.Sleep(300 * time.Millisecond)
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(
		fmt.Sprintf("http://127.0.0.1:%d/ping", lk.Port))
	if err != nil {
		t.Fatalf("杀掉 mcp 进程树后 serve 应仍可 ping: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ping 状态 = %d, want 200", resp.StatusCode)
	}
}

// 票 18 回归:MCP 拉起的 serve 就绪(写好实例锁)后不再往 stderr 写日志,
// 因此连续请求不会让 spawn.log 增长;请求日志仍完整落在 serve.log,
// 启动阶段的原因仍在 spawn.log 里。
func TestDetachedServeStopsStderrAfterReady(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过真实进程测试")
	}
	exe := buildMockit(t)
	home := t.TempDir()
	dataDir := filepath.Join(home, ".mockit")
	port := freePort18k(t)

	// 直接走生产中间进程路径:mockit serve --detach
	mid := exec.Command(exe, "serve", "--detach")
	mid.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"MOCKIT_DATA_DIR=" + dataDir,
		"MOCKIT_PORT=" + strconv.Itoa(port),
	}
	stdout, err := mid.StdoutPipe()
	if err != nil {
		t.Fatalf("中间进程 stdout 管道: %v", err)
	}
	var midErr bytes.Buffer
	mid.Stderr = &midErr
	if err := mid.Start(); err != nil {
		t.Fatalf("启动中间进程失败: %v", err)
	}
	pidLine, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil && err != io.EOF {
		t.Fatalf("读 serve pid 失败: %v(stderr: %s)", err, midErr.String())
	}
	if err := mid.Wait(); err != nil {
		t.Fatalf("中间进程退出异常: %v(stderr: %s)", err, midErr.String())
	}
	servePID, err := strconv.Atoi(strings.TrimSpace(pidLine))
	if err != nil || servePID <= 0 {
		t.Fatalf("中间进程未返回合法 serve pid(%q): %v", pidLine, err)
	}
	lk := waitLockReady(t, dataDir, 20*time.Second)

	t.Cleanup(func() {
		_ = lifecycle.Shutdown(dataDir)
		if !waitPIDGone(servePID, 5*time.Second) {
			_ = syscall.Kill(servePID, syscall.SIGTERM)
			if !waitPIDGone(servePID, 5*time.Second) {
				_ = syscall.Kill(servePID, syscall.SIGKILL)
			}
		}
	})

	spawnPath := filepath.Join(dataDir, "logs", "spawn.log")
	servePath := filepath.Join(dataDir, "logs", "serve.log")
	before := fileSize(t, spawnPath)
	if before == 0 {
		t.Fatalf("spawn.log 应保留启动阶段日志,当前为空(stderr: %s)", midErr.String())
	}

	client := &http.Client{Timeout: 3 * time.Second}
	base := fmt.Sprintf("http://127.0.0.1:%d", lk.Port)
	for i := 0; i < 20; i++ {
		resp, err := client.Get(base + "/ping")
		if err != nil {
			t.Fatalf("第 %d 个请求失败: %v", i+1, err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	// 请求日志写在响应之后,等 serve.log 收齐 20 行再量 spawn.log
	deadline := time.Now().Add(5 * time.Second)
	for {
		if strings.Count(fileText(t, servePath), "GET /ping") >= 20 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve.log 未收齐 20 条请求日志:\n%s", fileText(t, servePath))
		}
		time.Sleep(50 * time.Millisecond)
	}
	after := fileSize(t, spawnPath)
	if after != before {
		t.Fatalf("拉起后发 20 个请求,spawn.log 不应增长:前 %d 字节,后 %d 字节\n新增内容:\n%s",
			before, after, fileText(t, spawnPath))
	}
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return st.Size()
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// 真实端到端:serve 因配置错误启动失败时,ensure 的报错要带上
// spawn.log 里的最后一行原因,而不是只说“启动中退出”。
func TestEnsureReportsServeConfigError(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过真实进程测试")
	}
	exe := buildMockit(t)
	home := t.TempDir()
	dataDir := filepath.Join(home, ".mockit")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 坏配置:external_url 带 scheme(serve 启动前置校验会拒绝)
	if err := os.WriteFile(filepath.Join(home, ".mockit", "config.json"),
		[]byte(`{"external_url":"http://host"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// 中间进程按环境重新解析配置,必须与本测试的 cfg 一致
	t.Setenv("HOME", home)
	t.Setenv("MOCKIT_DATA_DIR", dataDir)
	t.Setenv("MOCKIT_PORT", strconv.Itoa(freePort18k(t)))

	oldExe := currentExe
	currentExe = func() (string, error) { return exe, nil }
	t.Cleanup(func() { currentExe = oldExe })
	shortenEnsureTimeouts(t)

	_, err := ensureServer(&config.Config{DataDir: dataDir}, defaultSpawnServe)
	if err == nil {
		t.Fatal("serve 配置错误应导致 ensure 报错")
	}
	for _, want := range []string{"serve 启动失败", "配置错误", "external_url 不能带 scheme"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误缺 %q:\n%s", want, err)
		}
	}
}

// TestFakeMCPProcess 是假 mcp helper:仅 MOCKIT_TEST_FAKE_MCP=1 时工作,
// 用生产路径 defaultSpawnServe 拉起 serve,打印 serve pid 后等 SIGTERM。
func TestFakeMCPProcess(t *testing.T) {
	if os.Getenv("MOCKIT_TEST_FAKE_MCP") != "1" {
		t.Skip("helper 进程专用")
	}
	exe := os.Getenv("MOCKIT_TEST_EXE")
	if exe == "" {
		t.Fatal("缺 MOCKIT_TEST_EXE")
	}
	currentExe = func() (string, error) { return exe, nil }
	pid, err := defaultSpawnServe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake mcp 拉起 serve 失败:", err)
		os.Exit(1)
	}
	fmt.Println(pid)
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM)
	<-c
}
