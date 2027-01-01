package mcp

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mockit/internal/lifecycle"
)

// TestWaitReviewedMatchesGetReview 已审时立即返回,且文本与
// mockit_get_review 完全一致(包括「下一步」)。
func TestWaitReviewedMatchesGetReview(t *testing.T) {
	const body = `{"id":"ab12cd","title":"登录页","project_key":"c:/work/proj-a","project_name":"proj-a","status":"reviewed","decision":"approve","chosen_variant":1,"comment":"可以","variants":[{"seq":1,"label":"A","kind":"html"}]}`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	toolText, isErr := s.callTool(context.Background(), "mockit_get_review", mustJSON(t, map[string]any{"id": "ab12cd"}))
	if isErr {
		t.Fatalf("get_review 不应失败: %s", toolText)
	}

	var out bytes.Buffer
	start := time.Now()
	code := s.waitCommand(context.Background(), "ab12cd", 2*time.Second, &out, io.Discard)
	if code != 0 {
		t.Fatalf("wait 已审应退出码 0,得 %d;stdout=%q", code, out.String())
	}
	if got := out.String(); got != toolText {
		t.Fatalf("wait 已审文本应与 get_review 完全一致:\nwait:\n%s\nget_review:\n%s", got, toolText)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("已审应立即返回,耗时 %v", elapsed)
	}
}

func TestWaitSinglePollIsCappedAt600Seconds(t *testing.T) {
	var gotQuery atomic.Value
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery.Store(r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ab12cd","title":"登录页","status":"reviewed","decision":"approve","chosen_variant":1,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	var out bytes.Buffer
	code := s.waitCommand(context.Background(), "ab12cd", time.Duration(WaitMaxTimeoutSeconds)*time.Second, &out, io.Discard)
	if code != 0 {
		t.Fatalf("wait 应成功,code=%d;stdout=%q", code, out.String())
	}
	if got, _ := gotQuery.Load().(string); got != "wait=600" {
		t.Fatalf("单次长轮询应封顶 600 秒,query=%q", got)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *lockedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// TestWaitWakesWithinOneSecond 等待中裁决后 1 秒内返回;返回前 stdout
// 保持空白,避免宿主把半截输出当成结果。
func TestWaitWakesWithinOneSecond(t *testing.T) {
	entered := make(chan struct{})
	var once sync.Once
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		time.Sleep(80 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ab12cd","title":"登录页","status":"reviewed","decision":"approve","chosen_variant":1,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	out := &lockedBuffer{}
	done := make(chan int, 1)
	start := time.Now()
	go func() {
		done <- s.waitCommand(context.Background(), "ab12cd", 2*time.Second, out, io.Discard)
	}()

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("wait 未发出长轮询请求")
	}
	if got := out.String(); got != "" {
		t.Fatalf("等待期间 stdout 应为空,得 %q", got)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("wait 裁决后应退出码 0,得 %d;stdout=%q", code, out.String())
		}
	case <-time.After(time.Second):
		t.Fatal("裁决后 1 秒内未返回")
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("裁决后应快速返回,耗时 %v", elapsed)
	}
	if !strings.Contains(out.String(), "下一步: 按候选 1 实现") {
		t.Fatalf("wait 结果应包含下一步:\n%s", out.String())
	}
}

func TestWaitTimeoutPrintsPendingLinksAndInstruction(t *testing.T) {
	var calls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ab12cd","title":"登录页","status":"pending","decision":"","chosen_variant":null,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	var out bytes.Buffer
	code := s.waitCommand(context.Background(), "ab12cd", 350*time.Millisecond, &out, io.Discard)
	if code != 0 {
		t.Fatalf("总超时应退出码 0,得 %d;stdout=%q", code, out.String())
	}
	port := backend.Listener.Addr().(*net.TCPAddr).Port
	for _, want := range []string{
		"pending(待审)",
		fmt.Sprintf("  本机: http://127.0.0.1:%d/s/ab12cd", port),
		fmt.Sprintf("  局域网: http://phone.test:%d/s/ab12cd", port),
		getReviewLinkInstruction,
		waitTimeoutInstruction(350 * time.Millisecond),
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("总超时输出缺 %q:\n%s", want, out.String())
		}
	}
	if calls.Load() < 1 {
		t.Fatalf("总超时前应至少查询一次,calls=%d", calls.Load())
	}
}

func TestWaitNotFoundFailsImmediately(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"提交不存在"}`, http.StatusNotFound)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	var out, errOut bytes.Buffer
	start := time.Now()
	code := s.waitCommand(context.Background(), "ab12cd", 2*time.Second, &out, &errOut)
	if code != 1 {
		t.Fatalf("404 应立即退出码 1,得 %d", code)
	}
	if out.String() != "" {
		t.Fatalf("404 不应写 stdout,得 %q", out.String())
	}
	if !strings.Contains(errOut.String(), "HTTP 404") {
		t.Fatalf("404 错误应写 stderr,得 %q", errOut.String())
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("404 应立即返回,耗时 %v", elapsed)
	}
}

func TestWaitRetriesAfterServeRestart(t *testing.T) {
	pending := `{"id":"ab12cd","title":"登录页","status":"pending","decision":"","chosen_variant":null,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`
	reviewed := `{"id":"ab12cd","title":"登录页","status":"reviewed","decision":"approve","chosen_variant":1,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`
	b2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reviewed)
	}))
	defer b2.Close()
	p2 := b2.Listener.Addr().(*net.TCPAddr).Port

	var currentPort atomic.Int64
	var oldCalls atomic.Int64
	b1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if oldCalls.Add(1) == 1 {
			currentPort.Store(int64(p2))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, pending)
			return
		}
		panic(http.ErrAbortHandler)
	}))
	defer b1.Close()
	currentPort.Store(int64(b1.Listener.Addr().(*net.TCPAddr).Port))

	var ensureCalls atomic.Int64
	s, _, _ := newTestSrv(t, b1.URL)
	s.ensure = func() (*lifecycle.Lock, error) {
		ensureCalls.Add(1)
		return &lifecycle.Lock{Port: int(currentPort.Load()), PID: os.Getpid(), Version: Version, Token: "t", BaseHost: "phone.test"}, nil
	}
	var retryIntervals []time.Duration
	var mu sync.Mutex
	s.waitSleep = func(context.Context, time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		retryIntervals = append(retryIntervals, waitRetryInitialInterval)
		return nil
	}

	var out bytes.Buffer
	code := s.waitCommand(context.Background(), "ab12cd", 2*time.Second, &out, io.Discard)
	if code != 0 {
		t.Fatalf("serve 重启后应继续等到裁决并退出码 0,得 %d;stdout=%q", code, out.String())
	}
	if ensureCalls.Load() < 2 {
		t.Fatalf("断线后应重新定位 serve,ensureCalls=%d", ensureCalls.Load())
	}
	if !strings.Contains(out.String(), "reviewed(已审)") {
		t.Fatalf("重启后应输出已审结果:\n%s", out.String())
	}
	mu.Lock()
	gotRetries := len(retryIntervals)
	mu.Unlock()
	if gotRetries != 1 || retryIntervals[0] != waitRetryInitialInterval {
		t.Fatalf("断线重试应从 1 秒退避开始,得 %v", retryIntervals)
	}
}

func TestWaitContextCancelReturns130(t *testing.T) {
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ab12cd","title":"登录页","status":"pending","decision":"","chosen_variant":null,"comment":"","variants":[]}`)
	}))
	defer backend.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	s, _, _ := newTestSrv(t, backend.URL)
	var out bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- s.waitCommand(ctx, "ab12cd", 2*time.Second, &out, io.Discard)
	}()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != 130 {
			t.Fatalf("取消应退出码 130,得 %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("取消后 1 秒内未返回")
	}
	if out.String() != "" {
		t.Fatalf("取消不应写 stdout,得 %q", out.String())
	}
}

func TestToolDefsAndSubmitInstructionDescribeWaitOrder(t *testing.T) {
	s, _, _ := newTestSrv(t, "")
	s.currentExePath = func() (string, error) { return "/opt/mockit/mockit", nil }

	var submit, getReview *toolDef
	defs := toolDefs()
	for i := range defs {
		switch defs[i].Name {
		case "mockit_submit":
			submit = &defs[i]
		case "mockit_get_review":
			getReview = &defs[i]
		}
	}
	if submit == nil || getReview == nil {
		t.Fatalf("工具清单缺 submit/get_review: %v", defs)
	}
	for _, want := range []string{"mockit wait", "最后一条消息", "后台运行"} {
		if !strings.Contains(submit.Description, want) {
			t.Fatalf("mockit_submit 描述缺 %q: %s", want, submit.Description)
		}
	}
	for _, want := range []string{"取回裁决", "无法后台运行 mockit wait", "最后一条消息"} {
		if !strings.Contains(getReview.Description, want) {
			t.Fatalf("mockit_get_review 描述缺 %q: %s", want, getReview.Description)
		}
	}

	instruction := s.submitLinkInstruction("abc123")
	wantCommand := "/opt/mockit/mockit wait abc123"
	for _, want := range []string{
		"接下来按顺序做:",
		"1. 能在后台运行命令的话",
		"后台运行: " + wantCommand,
		"2. 把以上审核链接全部写进本轮的最后一条消息",
		"不要在提交后直接调 mockit_get_review 挂起等待",
	} {
		if !strings.Contains(instruction, want) {
			t.Fatalf("submit 转告要求缺 %q:\n%s", want, instruction)
		}
	}
}

func TestWaitCommandExecutableQuoting(t *testing.T) {
	tests := []struct {
		path string
		goos string
		want string
	}{
		{"/opt/mockit/mockit", "darwin", "/opt/mockit/mockit"},
		{"/opt/mockit bin/mockit", "darwin", "'/opt/mockit bin/mockit'"},
		{`C:\Program Files\mockit.exe`, "windows", `"C:/Program Files/mockit.exe"`},
		{`C:\Users\li\mockit.exe`, "windows", `C:/Users/li/mockit.exe`},
	}
	for _, tt := range tests {
		if got := quoteExecutableForOS(tt.path, tt.goos); got != tt.want {
			t.Fatalf("quoteExecutableForOS(%q,%q) = %q,want %q", tt.path, tt.goos, got, tt.want)
		}
	}
}

func TestSubmitInstructionForCodexSkipsWait(t *testing.T) {
	if clientLacksWakeup([]byte(`{"clientInfo":{"name":"claude-code"}}`)) || clientLacksWakeup(nil) {
		t.Fatal("只有 Codex 应判为不会唤醒")
	}
	s := &server{noWakeup: clientLacksWakeup([]byte(`{"clientInfo":{"name":"codex-mcp-client"}}`))}
	got := s.submitLinkInstruction("abc123")
	if strings.Contains(got, "wait abc123") || !strings.Contains(got, "最后一条消息") {
		t.Fatalf("Codex 引导不应要求后台等待:%s", got)
	}
}
