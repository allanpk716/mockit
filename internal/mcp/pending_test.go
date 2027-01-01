package mcp

// MCP 启动恢复待审的测试:只读查询语义与“有待审才拉起 serve”的决策。
// 库夹具经 internal/store 构造(读它的公开 API,不改其实现)。

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"mockit/internal/lifecycle"
	"mockit/internal/store"
)

func TestPendingFilesCheck(t *testing.T) {
	// 没有库:安静地返回 false(新装环境,不是失败)
	ok, err := pendingFilesCheck(t.TempDir())
	if err != nil || ok {
		t.Fatalf("无库应返回 (false, nil), got (%v, %v)", ok, err)
	}

	// 有待审且页面文件未清理 → true
	dir := t.TempDir()
	mkSubmission(t, dir, "ab12cd", store.StatusPending, false)
	ok, err = pendingFilesCheck(dir)
	if err != nil || !ok {
		t.Fatalf("待审未清理应返回 true, got (%v, %v)", ok, err)
	}

	// 待审但页面文件已清理 → false(链接打开也只是“已清理”,不值得常驻 serve)
	dir = t.TempDir()
	mkSubmission(t, dir, "cd34ef", store.StatusPending, true)
	if err := markFilesDeleted(t, dir, "cd34ef"); err != nil {
		t.Fatal(err)
	}
	ok, err = pendingFilesCheck(dir)
	if err != nil || ok {
		t.Fatalf("待审但文件已清应返回 false, got (%v, %v)", ok, err)
	}

	// 已审 → false
	dir = t.TempDir()
	mkSubmission(t, dir, "ef56gh", store.StatusReviewed, false)
	ok, err = pendingFilesCheck(dir)
	if err != nil || ok {
		t.Fatalf("已审应返回 false, got (%v, %v)", ok, err)
	}

	// 坏库:返回错误(调用方静默写 stderr),不误报有待审
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mockit.db"), []byte("not a sqlite db"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err = pendingFilesCheck(dir)
	if err == nil || ok {
		t.Fatalf("坏库应返回 (false, error), got (%v, %v)", ok, err)
	}
}

func TestRestorePendingServe(t *testing.T) {
	old := pendingFilesCheck
	defer func() { pendingFilesCheck = old }()

	s, _, _ := newTestSrv(t, "")
	var ensured int32
	s.ensure = func() (*lifecycle.Lock, error) {
		atomic.AddInt32(&ensured, 1)
		return &lifecycle.Lock{Port: 1, PID: 1, Version: Version, Token: "t"}, nil
	}

	// 有待审 → 拉起
	pendingFilesCheck = func(string) (bool, error) { return true, nil }
	s.restorePendingServe()
	if n := atomic.LoadInt32(&ensured); n != 1 {
		t.Fatalf("有待审应拉起 serve, ensure 调用 %d 次", n)
	}

	// 没有待审 → 什么都不做
	pendingFilesCheck = func(string) (bool, error) { return false, nil }
	s.restorePendingServe()
	if n := atomic.LoadInt32(&ensured); n != 1 {
		t.Fatalf("无待审不应再拉起, ensure 调用 %d 次", n)
	}

	// 检查失败 → 静默,不拉起也不崩
	pendingFilesCheck = func(string) (bool, error) { return false, errors.New("库被锁") }
	s.restorePendingServe()
	if n := atomic.LoadInt32(&ensured); n != 1 {
		t.Fatalf("检查失败不应拉起, ensure 调用 %d 次", n)
	}

	// 拉起失败 → 静默不崩(恢复是尽力而为)
	pendingFilesCheck = func(string) (bool, error) { return true, nil }
	s.ensure = func() (*lifecycle.Lock, error) { return nil, errors.New("拉起失败") }
	s.restorePendingServe()
}

// mkSubmission 用 store 的公开 API 造一条提交并落状态。
func mkSubmission(t *testing.T, dir, id, status string, filesDeleted bool) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	if err := st.CreateSubmission(id, "标题", "", "p", "P", ""); err != nil {
		t.Fatalf("CreateSubmission: %v", err)
	}
	if err := st.AddVariant(id, 1, "A", store.KindHTML); err != nil {
		t.Fatalf("AddVariant: %v", err)
	}
	if status == store.StatusReviewed {
		if err := st.SaveReview(id, store.DecisionApprove, 1, "可以", false); err != nil {
			t.Fatalf("SaveReview: %v", err)
		}
	}
}

// markFilesDeleted 独立开库标记文件已清理(模拟清理调度跑过之后的状态)。
func markFilesDeleted(t *testing.T, dir, id string) error {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	return st.MarkFilesDeleted(id)
}

// 只读打开不会顺带建库:目录里没有 mockit.db 时保持没有。
func TestPendingFilesCheckReadOnlyDoesNotCreate(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := pendingFilesCheck(empty); err != nil {
		t.Fatalf("空目录应按无库处理: %v", err)
	}
	if _, err := os.Stat(filepath.Join(empty, "mockit.db")); !os.IsNotExist(err) {
		t.Fatalf("只读检查不得创建 mockit.db: %v", err)
	}
}
