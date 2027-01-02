// Package cleanup 实现 mockit 的定期清理(D5/F3/F7)。
//
// 语义(锚点判定都在 store 查询层,钉住豁免亦然):
//   - 页面文件到期(F3:锚点=提交时间):未审超期整条删(目录+记录),
//     已审超期删页面文件、记录留档至决策保留期满;其中 approve/choose
//     只删未选中的候选目录,选中的候选(后续实现的依据)保留到记录到期;
//   - 决策记录到期(F3:锚点=审核完成时间):先删整个提交目录,再删记录,
//     目录删失败则记录也不删,下轮重试。
//
// 节律(F7 定案):启动立即扫一遍,之后每 24 小时一扫。
package cleanup

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"mockit/internal/store"
)

// DefaultInterval 生产默认扫描间隔(F7:24 小时)。
const DefaultInterval = 24 * time.Hour

// idRe 合法提交 id(与服务端同口径:6 位小写 base36)。删目录前必须先过
// 这关:库被写坏出现空 id 时,filepath.Join(dataDir, "") 会得到数据目录
// 本身,RemoveAll 会把整库页面连根删掉。
var idRe = regexp.MustCompile(`^[0-9a-z]{6}$`)

// validID 判断提交 id 形态合法(仅形态,不查存在)。
func validID(id string) bool { return idRe.MatchString(id) }

// Start 启动清理循环:启动立即扫一遍,之后每 interval 扫一次
// (interval<=0 取 DefaultInterval;nowFn 为 nil 用 time.Now,供测试注入时钟)。
// 不阻塞,循环在后台 goroutine 执行;返回的 stop 阻塞至循环退出,可安全多次调用。
func Start(st *store.Store, dataDir string, pageDays, decisionDays int, lg *log.Logger, nowFn func() time.Time, interval time.Duration) (stop func()) {
	if nowFn == nil {
		nowFn = time.Now
	}
	if interval <= 0 {
		interval = DefaultInterval
	}
	stopCh := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once

	go func() {
		defer close(done)
		runOnce(st, dataDir, pageDays, decisionDays, nowFn(), lg) // F7:启动即扫,不等第一个 tick
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-t.C:
				runOnce(st, dataDir, pageDays, decisionDays, nowFn(), lg)
			}
		}
	}()

	return func() {
		once.Do(func() { close(stopCh) })
		<-done
	}
}

// runOnce 执行一轮清理,返回清理的条目数。单项失败记日志并跳过,不中断整轮。
func runOnce(st *store.Store, dataDir string, pageDays, decisionDays int, now time.Time, lg *log.Logger) int {
	cleaned := 0

	// 1) 页面文件到期:Whole=true 未审整条删;Whole=false 已审只删文件留记录。
	dues, err := st.DueFileCleanup(now.Unix(), pageDays)
	if err != nil {
		logf(lg, "cleanup: 查文件清理失败: %v", err)
	}
	for _, d := range dues {
		// 先校验 id 再拼路径(防坏数据把清理目标指向数据目录本身)
		if !validID(d.ID) {
			logf(lg, "cleanup: 提交 id 非法,跳过文件清理: %q", d.ID)
			continue
		}
		var err error
		if d.Whole || d.KeepSeq == 0 {
			// 未审整条删 / 已审打回:页面全删,记录按各自的保留规则处理
			err = os.RemoveAll(filepath.Join(dataDir, d.ID))
		} else {
			// approve/choose:只删未选中的候选目录;选中的候选是后续实现
			// 的依据,留到决策记录到期才随整目录一起删
			err = removeOtherVariants(dataDir, d.ID, d.KeepSeq)
		}
		if err != nil {
			logf(lg, "cleanup: 清页面 %s 失败: %v", d.ID, err)
			continue // 文件还在,记录同步动作(删/标记)一并跳过,下轮重试
		}
		if d.Whole {
			err = st.DeleteRecord(d.ID)
		} else {
			err = st.MarkFilesDeleted(d.ID)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			logf(lg, "cleanup: 更新记录 %s 失败: %v", d.ID, err)
			continue
		}
		cleaned++
	}

	// 2) 决策记录到期:此时页面文件按默认保留期(14<90)应已先一步清掉。
	ids, err := st.DueRecordCleanup(now.Unix(), decisionDays)
	if err != nil {
		logf(lg, "cleanup: 查记录清理失败: %v", err)
	}
	for _, id := range ids {
		// 删目录前校验 id 格式:空 id 会拼出数据目录本身,RemoveAll 会把
		// 整个数据目录删光(所有提交的页面与边车全没了)
		if !validID(id) {
			logf(lg, "cleanup: 提交 id 非法,跳过记录清理: %q", id)
			continue
		}
		// 先删目录再删记录:目录删失败就不动记录,下轮重试,避免留下
		// "记录已删但文件还在"的孤儿目录(那种目录永远没人再认领)。
		if err := os.RemoveAll(filepath.Join(dataDir, id)); err != nil {
			logf(lg, "cleanup: 删目录 %s 失败: %v", id, err)
			continue
		}
		if err := st.DeleteRecord(id); err != nil && !errors.Is(err, store.ErrNotFound) {
			logf(lg, "cleanup: 删记录 %s 失败: %v", id, err)
			continue
		}
		cleaned++
	}

	if cleaned > 0 {
		logf(lg, "cleanup: 本轮清理 %d 条", cleaned)
	}
	return cleaned
}

// removeOtherVariants 删除 <dataDir>/{id} 下除 v{keep} 外的候选目录。
// 其余文件(note.txt 边车等)不动,随选中候选一起留到记录到期统一清。
func removeOtherVariants(dataDir, id string, keep int) error {
	dir := filepath.Join(dataDir, id)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // 目录已不在(历史清理或手工移除),没有要删的
		}
		return err
	}
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "v") {
			continue // 只动候选目录,不动 note.txt 等其他文件
		}
		if seq, err := strconv.Atoi(name[1:]); err == nil && seq == keep {
			continue // 选中候选保留
		}
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// logf 在 lg 非 nil 时输出日志(logger 为清理循环的可选依赖)。
func logf(lg *log.Logger, format string, args ...any) {
	if lg != nil {
		lg.Printf(format, args...)
	}
}
