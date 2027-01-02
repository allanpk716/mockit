package store

// Submission 一条提交及其裁决与候选清单。
type Submission struct {
	ID            string
	Title         string
	Note          string
	ProjectKey    string
	ProjectName   string
	PreviousID    string // 上一轮提交 id;空=首轮,多轮修改重交时链起来
	Status        string // pending | reviewed;reviewed 为终态
	Decision      string // approve | reject | choose;""=未裁
	ChosenVariant int    // decision=choose 时被选中的候选 seq;0=无
	// NeedsChanges 裁决附加语义"选它,但要改":方向定为 decision 指向的
	// 候选(approve 视为唯一候选),按批注改完需再交审一次。不新增 decision
	// 枚举值——旧 MCP 只加列不破读,读到的是"选中+批注",行为与现状一致。
	NeedsChanges bool
	Comment      string // 用户批注
	CreatedAt    int64  // Unix 秒;页面文件清理锚点(F3 定案)
	ReviewedAt   int64  // Unix 秒;0=未审;决策记录清理锚点(F3 定案)
	Pinned       bool   // 钉住豁免一切清理
	// FilesDeleted 页面清理已执行(14 天到期那步)。不等于每个候选都不可看:
	// 选中候选会保留到决策记录到期,单个候选是否已清由调用方查磁盘判定。
	FilesDeleted bool
	Variants     []Variant
}

// Variant 一个候选(一个可切换查看的 mock 方案)。
type Variant struct {
	ID           int64
	SubmissionID string
	Seq          int    // 候选序号,1 起
	Label        string // 展示标签
	Kind         string // html | zip
	Entry        string // 包内入口文件,固定 index.html
}

// DueCleanup 一条到期清理项:Whole=true 整条删(未钉待审超期,目录+记录);
// Whole=false 仅清页面文件(未钉已审超期,记录留档至决策保留期满)。
type DueCleanup struct {
	ID string
	// Whole=true 整条删(未钉待审超期,目录+记录);false 仅清页面文件。
	Whole bool
	// KeepSeq 页面清理时须保留的候选序号(approve=1,choose=选中序号,
	// reject/整条删=0 不保留)。选中候选是后续实现的依据,留到记录到期。
	KeepSeq int
}
