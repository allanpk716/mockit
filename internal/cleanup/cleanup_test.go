package cleanup

import (
	"database/sql"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"mockit/internal/store"

	_ "modernc.org/sqlite" // 直连 mockit.db 插坏 id 记录(绕过 CreateSubmission)
)

// day 一天的秒数(与 store 测试同款常量)。
const day = 86400

func testStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func mustCreate(t *testing.T, s *store.Store, id string) {
	t.Helper()
	if err := s.CreateSubmission(id, "标题 "+id, "", "", "", ""); err != nil {
		t.Fatalf("CreateSubmission(%s): %v", id, err)
	}
}

func mustAddVariant(t *testing.T, s *store.Store, subID string, seq int) {
	t.Helper()
	if err := s.AddVariant(subID, seq, "方案", store.KindHTML); err != nil {
		t.Fatalf("AddVariant(%s,%d): %v", subID, seq, err)
	}
}

// makePageFiles 在 <dataDir>/{id}/ 下铺一套页面文件(v1/index.html + note.txt),
// 模拟提交管道的落盘布局,供清理删除。
func makePageFiles(t *testing.T, dataDir, id string) {
	t.Helper()
	dir := filepath.Join(dataDir, id, "v1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("铺页面文件 %s: %v", dir, err)
	}
	for _, f := range []string{filepath.Join(dir, "index.html"), filepath.Join(dataDir, id, "note.txt")} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatalf("写 %s: %v", f, err)
		}
	}
}

func dirExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return false
	}
	t.Fatalf("Stat %s: %v", path, err)
	return false
}

func mustGet(t *testing.T, s *store.Store, id string) *store.Submission {
	t.Helper()
	sub, err := s.Get(id)
	if err != nil {
		t.Fatalf("Get(%s): %v", id, err)
	}
	return sub
}

func isGone(t *testing.T, s *store.Store, id string) bool {
	t.Helper()
	_, err := s.Get(id)
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrNotFound):
		return true
	default:
		// 瞬时错误(SQLite忙/磁盘IO尖峰,高负载首跑实测偶发)按"未消失"处理,
		// 交给 waitFor 的轮询窗口重试;持续坏则最终以超时暴露。
		return false
	}
}

// discardLogger 丢日志的 logger(清理循环的可选依赖)。
func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }

// waitFor 轮询直到 cond 为真,超时 Fatal(给后台 goroutine 留调度余量)。
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("条件在超时前未满足")
}

// futureClock 返回"从 base 起跳到 days 天后"的固定时钟注入:
// 数据由 store 用真实当前时间写入(created_at≈base),清理视角下即已超期 days 天,
// 从而不用白盒改库就能构造"老数据"。
func futureClock(base time.Time, days int) func() time.Time {
	return func() time.Time { return base.Add(time.Duration(days) * 24 * time.Hour) }
}

func TestRunOncePendingExpiredWholeDelete(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	mustCreate(t, s, "oldpen")
	mustAddVariant(t, s, "oldpen", 1)
	makePageFiles(t, dataDir, "oldpen")

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base.Add(30*24*time.Hour), discardLogger())

	if cleaned != 1 {
		t.Errorf("清理条数 = %d,想 1", cleaned)
	}
	if dirExists(t, filepath.Join(dataDir, "oldpen")) {
		t.Error("未审超期应整条删:目录仍在")
	}
	if !isGone(t, s, "oldpen") {
		t.Error("未审超期应整条删:记录仍在")
	}
}

// TestRunOnceReviewedExpiredKeepsChosen 已审 approve/choose 页面到期只删
// 未选中的候选目录:选中的候选(approve 视为唯一候选 v1)是后续实现的
// 依据,留到决策记录到期;files_deleted 仍照标,详情页按目录是否在盘判
// cleaned。
func TestRunOnceReviewedExpiredKeepsChosen(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	mustCreate(t, s, "oldrev")
	for seq := 1; seq <= 3; seq++ {
		mustAddVariant(t, s, "oldrev", seq)
	}
	// 三个候选目录都铺上文件,选 2 号:到期后 v1/v3 应删,v2 留
	for seq := 1; seq <= 3; seq++ {
		dir := filepath.Join(dataDir, "oldrev", "v"+strconv.Itoa(seq))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("铺候选 %d 目录: %v", seq, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("x"), 0o644); err != nil {
			t.Fatalf("铺候选 %d 文件: %v", seq, err)
		}
	}
	if err := s.SaveReview("oldrev", store.DecisionChoose, 2, "", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base.Add(30*24*time.Hour), discardLogger())

	if cleaned != 1 {
		t.Errorf("清理条数 = %d,想 1", cleaned)
	}
	if !dirExists(t, filepath.Join(dataDir, "oldrev", "v2")) {
		t.Error("选中的候选 2 应保留到决策记录到期")
	}
	for _, gone := range []string{"v1", "v3"} {
		if dirExists(t, filepath.Join(dataDir, "oldrev", gone)) {
			t.Errorf("未选中的候选 %s 应删", gone)
		}
	}
	sub := mustGet(t, s, "oldrev")
	if sub.Status != store.StatusReviewed {
		t.Errorf("记录应留档,status = %q,想 reviewed", sub.Status)
	}
	if !sub.FilesDeleted {
		t.Error("记录应留档且 files_deleted=1,得到 false")
	}
}

// TestRunOnceReviewedApproveKeepsV1 approve 的选中候选视为 v1(库里
// chosen_variant 为 NULL),页面清理同样只删其余候选。
func TestRunOnceReviewedApproveKeepsV1(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	mustCreate(t, s, "appr01")
	mustAddVariant(t, s, "appr01", 1)
	mustAddVariant(t, s, "appr01", 2)
	for _, seq := range []string{"v1", "v2"} {
		dir := filepath.Join(dataDir, "appr01", seq)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("铺候选目录 %s: %v", seq, err)
		}
	}
	if err := s.SaveReview("appr01", store.DecisionApprove, 0, "", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base.Add(30*24*time.Hour), discardLogger())

	if cleaned != 1 {
		t.Errorf("清理条数 = %d,想 1", cleaned)
	}
	if !dirExists(t, filepath.Join(dataDir, "appr01", "v1")) {
		t.Error("approve 应保留 v1 到决策记录到期")
	}
	if dirExists(t, filepath.Join(dataDir, "appr01", "v2")) {
		t.Error("approve 的其余候选应删")
	}
}

// TestRunOnceReviewedRejectDeletesAll 打回没有选中候选,页面到期仍全删。
func TestRunOnceReviewedRejectDeletesAll(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	mustCreate(t, s, "rejt01")
	mustAddVariant(t, s, "rejt01", 1)
	mustAddVariant(t, s, "rejt01", 2)
	makePageFiles(t, dataDir, "rejt01")
	if err := s.SaveReview("rejt01", store.DecisionReject, 0, "不行", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "rejt01", "v2"), 0o755); err != nil {
		t.Fatalf("铺 v2: %v", err)
	}

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base.Add(30*24*time.Hour), discardLogger())

	if cleaned != 1 {
		t.Errorf("清理条数 = %d,想 1", cleaned)
	}
	if dirExists(t, filepath.Join(dataDir, "rejt01")) {
		t.Error("打回页面到期应整目录删")
	}
	if sub := mustGet(t, s, "rejt01"); !sub.FilesDeleted {
		t.Error("打回清理后应标 files_deleted=1")
	}
}

func TestRunOnceRecordExpiredAfterDecisionDays(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	mustCreate(t, s, "oldrec")
	mustAddVariant(t, s, "oldrec", 1)
	if err := s.SaveReview("oldrec", store.DecisionApprove, 0, "", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	// 文件已在更早一轮按 14 天保留期清掉,此处只考 90 天记录到期
	if err := s.MarkFilesDeleted("oldrec"); err != nil {
		t.Fatalf("MarkFilesDeleted: %v", err)
	}

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base.Add(91*24*time.Hour), discardLogger())

	if cleaned != 1 {
		t.Errorf("清理条数 = %d,想 1", cleaned)
	}
	if !isGone(t, s, "oldrec") {
		t.Error("reviewed_at 超 90 天,记录应删")
	}
}

// TestRunOnceReviewedExpiredNoteRetained 记录留档语义:已审提交 14 天
// 文件清理删掉整个目录(连带旧管道的 note.txt 边车)后,入库的 note
// 仍随记录留档至决策保留期满,Get 照常读出。
func TestRunOnceReviewedExpiredNoteRetained(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	if err := s.CreateSubmission("oldnot", "带备注的提交", "留档备注", "", "", ""); err != nil {
		t.Fatalf("CreateSubmission: %v", err)
	}
	mustAddVariant(t, s, "oldnot", 1)
	makePageFiles(t, dataDir, "oldnot") // 铺 v1/index.html + note.txt,模拟旧管道落盘布局
	if err := s.SaveReview("oldnot", store.DecisionApprove, 0, "", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base.Add(30*24*time.Hour), discardLogger())

	if cleaned != 1 {
		t.Errorf("清理条数 = %d,想 1", cleaned)
	}
	// approve 保留 v1:目录与 note.txt 边车都仍在,但记录照标 files_deleted
	if !dirExists(t, filepath.Join(dataDir, "oldnot")) {
		t.Error("approve 的选中候选目录应保留")
	}
	sub := mustGet(t, s, "oldnot")
	if sub.Note != "留档备注" {
		t.Errorf("note 应随记录留档(不随目录清理丢失),得 %q", sub.Note)
	}
	if !sub.FilesDeleted {
		t.Error("页面清理已执行,应标 files_deleted=1")
	}
}

func TestRunOncePinnedExempt(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()

	// 三种"若不钉住都会被清"的形态,钉住后应全不动
	mustCreate(t, s, "pinpen") // 未审超期 → 本应整条删
	mustAddVariant(t, s, "pinpen", 1)
	makePageFiles(t, dataDir, "pinpen")
	if err := s.SetPinned("pinpen", true); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}

	mustCreate(t, s, "pinrev") // 已审超期 → 本应删文件
	mustAddVariant(t, s, "pinrev", 1)
	makePageFiles(t, dataDir, "pinrev")
	if err := s.SaveReview("pinrev", store.DecisionApprove, 0, "", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	if err := s.SetPinned("pinrev", true); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}

	mustCreate(t, s, "pinrec") // reviewed_at 超 90 天 → 本应删记录
	if err := s.SaveReview("pinrec", store.DecisionApprove, 0, "", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	if err := s.SetPinned("pinrec", true); err != nil {
		t.Fatalf("SetPinned: %v", err)
	}

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base.Add(120*24*time.Hour), discardLogger())

	if cleaned != 0 {
		t.Errorf("钉住应全豁免,清理条数 = %d,想 0", cleaned)
	}
	for _, id := range []string{"pinpen", "pinrev", "pinrec"} {
		if !isGone(t, s, id) {
			continue // isGone=false 才是期望,直接取反断言
		}
		t.Errorf("钉住的 %s 记录不应被删", id)
	}
	if !dirExists(t, filepath.Join(dataDir, "pinpen")) || !dirExists(t, filepath.Join(dataDir, "pinrev")) {
		t.Error("钉住的目录不应被删")
	}
	if sub := mustGet(t, s, "pinrev"); sub.FilesDeleted {
		t.Error("钉住的 pinrev 不应被标 files_deleted")
	}
}

func TestRunOnceEmptyStoreNoop(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	if cleaned := runOnce(s, dataDir, 14, 90, time.Now(), discardLogger()); cleaned != 0 {
		t.Errorf("空库清理条数 = %d,想 0", cleaned)
	}
}

func TestStartScansImmediately(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	mustCreate(t, s, "due001")
	makePageFiles(t, dataDir, "due001")

	base := time.Now()
	// 间隔拉到 1 小时:若启动不立即扫,首扫要等 1 小时,2 秒超时内必失败 → 恰好证明"启动即扫"
	stop := Start(s, dataDir, 14, 90, discardLogger(), futureClock(base, 30), time.Hour)
	defer stop()

	waitFor(t, 8*time.Second, func() bool { return isGone(t, s, "due001") })
}

func TestStartRescansOnInterval(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	base := time.Now()
	stop := Start(s, dataDir, 14, 90, discardLogger(), futureClock(base, 30), 25*time.Millisecond)
	defer stop()

	// 先吃掉首扫(先铺文件后插库:插库瞬间 25ms tick 就会删目录,反过来会与 MkdirAll 赛跑)
	makePageFiles(t, dataDir, "early1")
	mustCreate(t, s, "early1")
	waitFor(t, 8*time.Second, func() bool { return isGone(t, s, "early1") })

	// 首扫已过,late01 只能被后续 ticker 轮扫到(同样先铺文件后插库)
	makePageFiles(t, dataDir, "late01")
	mustCreate(t, s, "late01")
	waitFor(t, 8*time.Second, func() bool { return isGone(t, s, "late01") })
}

func TestStartStop(t *testing.T) {
	s := testStore(t)
	base := time.Now()
	stop := Start(s, t.TempDir(), 14, 90, discardLogger(), futureClock(base, 30), time.Hour)
	stop() // 阻塞至循环退出
	stop() // 二次调用必须安全不 panic
}

// TestRunOnceRecordExpiredRemovesKeptDir 记录到期先删整个提交目录再删记录:
// 页面清理时保留下来的选中候选(及其目录)此时一并消失。
func TestRunOnceRecordExpiredRemovesKeptDir(t *testing.T) {
	s := testStore(t)
	dataDir := t.TempDir()
	mustCreate(t, s, "oldrec")
	mustAddVariant(t, s, "oldrec", 1)
	mustAddVariant(t, s, "oldrec", 2)
	// 页面布局:choose 2 → 页面清理后 v1 已删、v2 保留
	for _, seq := range []string{"v1", "v2"} {
		dir := filepath.Join(dataDir, "oldrec", seq)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("铺候选目录 %s: %v", seq, err)
		}
	}
	if err := s.SaveReview("oldrec", store.DecisionChoose, 2, "", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	base := time.Now()
	// 第一步:14 天页面到期 → 只删 v1,保 v2
	if cleaned := runOnce(s, dataDir, 14, 90, base.Add(30*24*time.Hour), discardLogger()); cleaned != 1 {
		t.Fatalf("页面清理条数 = %d,想 1", cleaned)
	}
	if !dirExists(t, filepath.Join(dataDir, "oldrec", "v2")) {
		t.Fatal("页面到期后选中候选 v2 应保留")
	}
	// 第二步:90 天记录到期 → 整目录(含保留下来的 v2)随记录一并删
	if cleaned := runOnce(s, dataDir, 14, 90, base.Add(91*24*time.Hour), discardLogger()); cleaned != 1 {
		t.Fatalf("记录清理条数 = %d,想 1", cleaned)
	}
	if dirExists(t, filepath.Join(dataDir, "oldrec")) {
		t.Error("记录到期应先删整个提交目录")
	}
	if !isGone(t, s, "oldrec") {
		t.Error("记录到期应删记录")
	}
}

// TestRunOnceRecordInvalidIDGuard 删目录前校验 id 格式:库里被写坏的空 id
// 若不拦,filepath.Join(dataDir,"") 会指向数据目录本身,RemoveAll 会把整库
// 页面连根删掉。此处连同其他提交的文件一起守护。
func TestRunOnceRecordInvalidIDGuard(t *testing.T) {
	dataDir := t.TempDir()
	// 库与文件同目录,便于直连插坏记录
	s, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	// 一个正常提交(文件保留,供"数据目录没被整锅端"断言用)
	mustCreate(t, s, "keep01")
	mustAddVariant(t, s, "keep01", 1)
	makePageFiles(t, dataDir, "keep01")

	// 直插一行 id 为空、已审且 reviewed_at 超期的坏记录(绕过 CreateSubmission)
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "mockit.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO submissions (id,title,status,decision,reviewed_at,created_at)
		VALUES ('','坏记录','reviewed','approve',1,1)`); err != nil {
		t.Fatalf("插坏记录: %v", err)
	}
	_ = db.Close()

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base, discardLogger())

	if cleaned != 0 {
		t.Errorf("坏 id 不应被清理,清理条数 = %d", cleaned)
	}
	// 空串 id 在 Go map/查询里与"不存在"难区分,此处只关心两件事:
	// 数据目录未被整锅端、正常提交的文件完好
	if !dirExists(t, filepath.Join(dataDir, "keep01", "v1")) {
		t.Fatal("空 id 未被拦下,数据目录被整锅端(keep01 文件没了)")
	}
}

// TestRunOnceRecordDirDeleteFailureKeepsRecord 记录到期删目录失败则不删
// 记录,下轮重试(避免留下"记录已删、文件还在"的孤儿目录)。
func TestRunOnceRecordDirDeleteFailureKeepsRecord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("权限式失败注入依赖 POSIX 目录写位,Windows 跳过")
	}
	if os.Geteuid() == 0 {
		t.Skip("root 不受目录写位约束,无法注入删除失败")
	}
	s := testStore(t)
	dataDir := t.TempDir()
	mustCreate(t, s, "oldrec")
	mustAddVariant(t, s, "oldrec", 1)
	if err := s.SaveReview("oldrec", store.DecisionApprove, 0, "", false); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	// 文件按更早一轮页面清理已清(files_deleted=1),本测只考记录到期的删目录失败
	if err := s.MarkFilesDeleted("oldrec"); err != nil {
		t.Fatalf("MarkFilesDeleted: %v", err)
	}
	makePageFiles(t, dataDir, "oldrec")

	// 收掉数据目录写位:<data>/<id> 的删除需要父目录可写 → RemoveAll 失败
	if err := os.Chmod(dataDir, 0o555); err != nil {
		t.Fatalf("chmod 数据目录: %v", err)
	}
	defer func() {
		_ = os.Chmod(dataDir, 0o755) // 还原,TempDir 清理才删得动
	}()

	base := time.Now()
	cleaned := runOnce(s, dataDir, 14, 90, base.Add(91*24*time.Hour), discardLogger())
	if cleaned != 0 {
		t.Errorf("删目录失败时不应计清理,得 %d", cleaned)
	}
	if isGone(t, s, "oldrec") {
		t.Fatal("删目录失败时记录必须保留,供下轮重试")
	}

	// 还原权限后同一条数据应能在下一轮被清干净(重试语义)
	_ = os.Chmod(dataDir, 0o755)
	if cleaned := runOnce(s, dataDir, 14, 90, base.Add(91*24*time.Hour), discardLogger()); cleaned != 1 {
		t.Fatalf("权限还原后重试应清 1 条,得 %d", cleaned)
	}
	if !isGone(t, s, "oldrec") || dirExists(t, filepath.Join(dataDir, "oldrec")) {
		t.Fatal("重试后记录与目录都应删净")
	}
}
