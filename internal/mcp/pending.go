package mcp

// MCP 启动时恢复未审链接:
//
// 电脑重启后 serve 不在,之前发给用户的审核链接会一直打不开。mockit mcp
// 启动后在后台(不阻塞握手)检查本地库:存在“待审且页面文件未清理”的
// 提交时才拉起 serve;没有待审就什么都不做,不为空库常驻一个服务。
// 查询只读打开(mode=ro),绝不建库/写库;任何失败静默写 stderr——恢复
// 是尽力而为,不能拖垮 MCP 握手。

import (
	"database/sql"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // 纯 Go SQLite 驱动,与 store 共用
)

// restoreExitWait 是会话结束时给后台恢复留的收尾期限:正常路径查完
// 待审(毫秒级)立即返回;确需拉起 serve 时也只等这么多,不拖住退出。
// 包级变量,测试可缩短。
var restoreExitWait = 5 * time.Second

// pendingFilesCheck 报告 dataDir/mockit.db 里是否有“待审且文件未清理”的
// 提交。包级变量,测试注入假库/假结果。
var pendingFilesCheck = func(dataDir string) (bool, error) {
	dbPath := filepath.Join(dataDir, "mockit.db")
	if _, err := os.Stat(dbPath); err != nil {
		if os.IsNotExist(err) {
			return false, nil // 库都不在:正常的新装环境,不算失败
		}
		return false, err
	}
	// 必须用 file: URI 形态携带 mode=ro,驱动才会把参数交给 SQLite;
	// 纯路径 + ?mode=ro 会被当普通文件名,变成可写打开(驱动文档)。
	db, err := sql.Open("sqlite", sqliteReadOnlyDSN(dbPath))
	if err != nil {
		return false, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var n int
	// files_deleted=0:页面文件还在(清掉的旧提交链接打开也只是“已清理”,
	// 不值得为它常驻 serve)
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM submissions WHERE status = 'pending' AND files_deleted = 0`,
	).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// sqliteReadOnlyDSN 构造只读打开的 file: URI。Windows 盘符路径用
// file:///C:/… 形态,Unix 绝对路径用 file:/…。
func sqliteReadOnlyDSN(p string) string {
	u := "file:" + filepath.ToSlash(p)
	if filepath.VolumeName(p) != "" {
		u = "file:///" + filepath.ToSlash(p)
	}
	return u + "?mode=ro"
}

// restorePendingServe 是 Run 启动时调用的后台恢复入口:
// 有未清理待审 → ensureServer 拉起 serve;失败静默记 stderr。
func (s *server) restorePendingServe() {
	if s.cfg == nil {
		return
	}
	ok, err := pendingFilesCheck(s.cfg.DataDir)
	if err != nil {
		s.logf("恢复待审 serve:读取待审状态失败(忽略): %v", err)
		return
	}
	if !ok {
		return
	}
	if _, err := s.ensure(); err != nil {
		s.logf("恢复待审 serve:拉起 serve 失败(忽略): %v", errText(err))
	}
}
