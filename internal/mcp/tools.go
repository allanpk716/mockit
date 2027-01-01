package mcp

// 四工具(mockit_submit / mockit_get_review / mockit_list /
// mockit_upgrade)与 serve 定位;mockit_upgrade 实现在 upgrade_tool.go。
//
// URL 红线(F1 由 D16 取代后的现行口径,票 09):
//   - submit / get_review 成功输出对外 URL:实时枚举的全部候选地址
//     (本机/局域网/虚拟局域网/固定地址)+ 实例锁实际端口(IPv6 加方括号,
//     F8)——这是产品输出,允许;
//   - 一切错误文案不得携带内部 URL(127.0.0.1 环回等,经 errText 清洗);
//   - get_review 待审时附审核链接(F6 修订,见 docs/adr/0002);已审结果与
//     list 不含 URL。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"mockit/internal/lifecycle"
	"mockit/internal/netaddr"
	"mockit/internal/upgrade"
)

// maxFileBytes 单候选文件上限(spec 内容管道:单文件 ≤20MB)。
const maxFileBytes = 20 << 20

// errText 把错误压成可给 agent 看的一行文本(F1:工具输出零 URL)。
// Go http 客户端请求失败的错误原文自带完整 URL(形如
// Get "http://127.0.0.1:port/path": dial tcp ...),弱 agent 会把它当审核
// 链接贴给用户;这里剥掉 *url.Error 外壳只留底层原因(dial tcp ...),
// 非 url.Error 原样返回。
func errText(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err.Error()
	}
	return err.Error()
}

// ---- tools/list ----

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolsListResult struct {
	Tools []toolDef `json:"tools"`
}

// toolDefs 返回三工具的参数 schema(形状按票面「MCP 工具面」)。
func toolDefs() []toolDef {
	return []toolDef{
		{
			Name:        "mockit_submit",
			Description: "提交 1~6 个候选 mock(单 HTML 或 zip)供用户对比拍板;返回提交 id 与全部审核链接(本机/局域网/虚拟局域网,任选一个能打开的)。用户看不到工具返回内容:拿到后先按结果末尾的顺序做——能后台运行就先启动 mockit wait,再把全部审核链接写进本轮最后一条消息并结束本轮;没有后台等待时,请用户选好后回一句话再取回结果。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"title": map[string]any{"type": "string", "description": "提交标题"},
					"note":  map[string]any{"type": "string", "description": "补充说明(可选)"},
					"variants": map[string]any{
						"type":        "array",
						"description": "候选清单,1~6 个;每个为内联 html 或本地 path 之一",
						"minItems":    1,
						"maxItems":    6,
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"label": map[string]any{"type": "string", "description": "候选标签"},
								"html":  map[string]any{"type": "string", "description": "内联 HTML 内容;与 path 二选一"},
								"path":  map[string]any{"type": "string", "description": "本地文件路径(.html/.htm/.zip);与 html 二选一"},
							},
							"required": []string{"label"},
						},
					},
					"previous_id": map[string]any{
						"type":        "string",
						"description": "上一轮的提交 id;按上一轮批注修改后重新提交时填,首轮留空",
					},
				},
				"required": []string{"title", "variants"},
			},
		},
		{
			Name:        "mockit_get_review",
			Description: "取回裁决;wait 仅用于用户已经看到审核链接、且无法后台运行 mockit wait 的情形。按提交 id 返回状态/裁决/选中候选/批注。可选 wait(整数秒,0~600):已审或未传 wait 时立即返回;待审时挂起等待,用户一裁决即返回裁决与批注;等到超时返回的仍是待审状态,属正常结果,可再调一次继续等待。待审时结果附全部审核链接,须把全部地址写进本轮最后一条消息(每个地址单独一行、写明用途)。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{"type": "string", "description": "提交 id"},
					"wait": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"maximum":     600,
						"description": "等待裁决的秒数(0~600,可选):待审时挂起至裁决或超时;超时返回待审属正常,可再调",
					},
				},
				"required": []string{"id"},
			},
		},
		{
			Name:        "mockit_list",
			Description: "列出提交(可按状态过滤、限条数);默认只列当前项目的提交;all=true 列出全部项目。返回 id/标题/状态简列。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status": map[string]any{"type": "string", "enum": []string{"pending", "reviewed"}, "description": "按状态过滤(可选)"},
					"limit":  map[string]any{"type": "integer", "description": "返回条数上限(可选)"},
					"all":    map[string]any{"type": "boolean", "description": "默认只列当前项目的提交;all=true 列出全部项目"},
				},
			},
		},
		{
			Name:        "mockit_upgrade",
			Description: "升级 mockit 或查看升级版本:check_only=true 只查当前/最新版本不安装;默认执行完整升级(可用 version 指定目标版本 vX.Y.Z,含降级)。仅在用户明确要求升级或查看升级版本时调用,勿自发升级。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"version":    map[string]any{"type": "string", "description": "目标版本 vX.Y.Z(可选;省略升到最新;降级须显式指定)"},
					"check_only": map[string]any{"type": "boolean", "description": "只查询当前/最新版本,不安装(可选)"},
				},
			},
		},
	}
}

// callTool 分发工具调用;返回 (结果文本, 是否工具级错误)。ctx 随调用
// 下发到 HTTP 请求,收到取消通知即中断(规格 #4 票 08)。
func (s *server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (string, bool) {
	if len(rawArgs) == 0 {
		rawArgs = json.RawMessage("{}")
	}
	switch name {
	case "mockit_submit":
		return s.toolSubmit(ctx, rawArgs)
	case "mockit_get_review":
		return s.toolGetReview(ctx, rawArgs)
	case "mockit_list":
		return s.toolList(ctx, rawArgs)
	case "mockit_upgrade":
		return s.toolUpgrade(ctx, rawArgs)
	default:
		return fmt.Sprintf("未知工具 %q(可用:mockit_submit / mockit_get_review / mockit_list / mockit_upgrade)", name), true
	}
}

// resolveLock 定位 serve(票 08 ensure 协议:复用/停旧换新/拉起),返回
// 实例 lock——端口拼内部 API 基址,base_host+端口拼对外 URL(票 09)。
// MCP 只读锁,不自探网卡。ensure 错误再过一道 errText(纵深防御,
// 杜绝内部 URL 泄漏进工具输出)。
func (s *server) resolveLock() (*lifecycle.Lock, error) {
	if s.ensure == nil {
		return nil, errors.New("serve 定位未配置(ensure 缺失)")
	}
	lk, err := s.ensure()
	if err != nil {
		s.logf("定位/拉起 serve 失败: %v", err)
		return nil, errors.New(errText(err))
	}
	// ADR 0001/票 13:serve 比本 MCP 新时直接复用,但在本进程的工具结果
	// 末尾提示一次"请重启 Claude Code"(每进程一次)。
	if sv, ok := upgrade.ParseSemver(lk.Version); ok {
		if mv, ok2 := upgrade.ParseSemver(Version); ok2 && sv.Cmp(mv) > 0 {
			s.notices.add(noticeKindServeNewer, serveNewerNotice(Version, lk.Version))
		}
	}
	return lk, nil
}

// apiBase 由实例锁实际端口拼内部 API 基址(仅内部请求用,绝不进入工具输出)。
// 端口恒取 lock.Port:配置端口永不进入 URL,漂移自动跟随(D16)。
func apiBase(lk *lifecycle.Lock) string {
	return fmt.Sprintf("http://127.0.0.1:%d", lk.Port)
}

// reviewLinks 把实时枚举的全部候选地址按统一格式写进结果文本:
// 每个地址两行(链接 + 用途说明);转告要求由 linkInstruction 单独追加,
// submit 的候选清单可以插在两者之间。
// 端口取实例锁实际端口(漂移自动跟随);地址枚举失败时 netaddr 仍会给
// local,不会出现“无法确定手机可达地址”的失败。
func (s *server) reviewLinks(b *strings.Builder, lk *lifecycle.Lock, path string) {
	addrs := s.listAddresses(s.cfg.ExternalURL, s.cfg.Addr)
	if len(addrs) == 0 {
		// 防御:netaddr.List 承诺非空,注入桩给出空清单时也别让文本残缺。
		fmt.Fprintf(b, "审核链接: http://127.0.0.1:%d%s\n", lk.Port, path)
	} else {
		b.WriteString("审核链接(任选一个能打开的):\n")
		for _, a := range addrs {
			fmt.Fprintf(b, "  %s: %s\n    %s\n", a.Kind.Label(), netaddr.URL(a, lk.Port, path), a.Kind.Hint())
		}
	}
}

// getReviewLinkInstruction 是待审 get_review 的简短转告要求:链接必须
// 出现在本轮最后一条消息;只有无法后台运行 mockit wait 时才继续用
// get_review 的 wait 参数。
const getReviewLinkInstruction = "把以上审核链接全部写进本轮的最后一条消息(每个地址单独一行,写明用途,由用户挑能打开的),然后结束本轮;只有在无法后台运行 mockit wait 时,才请用户选好后回一句话,再调 mockit_get_review 取结果。"

// ---- HTTP 薄封装 ----

func (s *server) apiPost(ctx context.Context, base, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, b, nil
}

func (s *server) apiGet(ctx context.Context, base, path string) (int, []byte, error) {
	return httpGet(ctx, s.httpc, base+path)
}

// apiGetLong 同 apiGet 但走无固定超时的长轮询客户端(带 wait 的调用用),
// 超时由调用方注入的 ctx deadline 控制(票 09)。
func (s *server) apiGetLong(ctx context.Context, base, path string) (int, []byte, error) {
	return httpGet(ctx, waitHTTPClient, base+path)
}

// httpGet 用给定客户端发 GET;ctx 随请求下发,取消即中断。
func httpGet(ctx context.Context, client *http.Client, url string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, b, nil
}

// apiErrText 把非 2xx 响应压成一行错误文本(截长 body)。
func apiErrText(action string, status int, body []byte) string {
	snippet := strings.TrimSpace(string(body))
	if len(snippet) > 300 {
		snippet = snippet[:300] + "…"
	}
	if snippet == "" {
		return fmt.Sprintf("%s失败:serve 返回 HTTP %d", action, status)
	}
	return fmt.Sprintf("%s失败:serve 返回 HTTP %d: %s", action, status, snippet)
}

// statusText 给状态值加中文注记。
func statusText(st string) string {
	switch st {
	case "pending":
		return "pending(待审)"
	case "reviewed":
		return "reviewed(已审)"
	default:
		return st
	}
}

// ---- mockit_submit ----

type variantArg struct {
	Label string `json:"label"`
	HTML  string `json:"html"`
	Path  string `json:"path"`
}

type submitArgs struct {
	Title      string       `json:"title"`
	Note       string       `json:"note"`
	Variants   []variantArg `json:"variants"`
	PreviousID string       `json:"previous_id"`
}

type payloadVariant struct {
	Label      string `json:"label"`
	Kind       string `json:"kind"` // html | zip
	ContentB64 string `json:"content_b64"`
}

type submitPayload struct {
	Title       string           `json:"title"`
	Note        string           `json:"note"`
	ProjectKey  string           `json:"project_key"`
	ProjectName string           `json:"project_name"`
	PreviousID  string           `json:"previous_id"`
	Variants    []payloadVariant `json:"variants"`
}

// submitResponse 承接 server 的提交响应(subToJSON 形状):候选在
// variants 数组里,无 variant_count 字段——候选数取 len(Variants)。
type submitResponse struct {
	ID       string         `json:"id"`
	Status   string         `json:"status"`
	Variants []variantBrief `json:"variants"`
}

func (s *server) toolSubmit(ctx context.Context, raw json.RawMessage) (string, bool) {
	var a submitArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "参数解析失败: " + err.Error(), true
	}
	if strings.TrimSpace(a.Title) == "" {
		return "title 不能为空", true
	}
	if len(a.Variants) == 0 || len(a.Variants) > 6 {
		return "候选数须在 1~6 个", true
	}
	project := s.project()
	payload := submitPayload{
		Title:       a.Title,
		Note:        a.Note,
		ProjectKey:  project.Key,
		ProjectName: project.Name,
		PreviousID:  strings.TrimSpace(a.PreviousID),
	}
	for i, v := range a.Variants {
		content, kind, err := variantContent(v)
		if err != nil {
			return fmt.Sprintf("候选 %d(%s): %v", i+1, v.Label, err), true
		}
		payload.Variants = append(payload.Variants, payloadVariant{
			Label:      v.Label,
			Kind:       kind,
			ContentB64: base64.StdEncoding.EncodeToString(content),
		})
	}
	// 先定位 serve(票 08 ensure 协议)。地址在提交成功后按返回 id 实时
	// 枚举——先拼后发会在“地址枚举失败”时白白拦下一条本机可审的提交。
	lk, err := s.resolveLock()
	if err != nil {
		return err.Error(), true
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "请求序列化失败: " + err.Error(), true
	}
	status, respBody, err := s.apiPost(ctx, apiBase(lk), "/api/submissions", body)
	if err != nil {
		return fmt.Sprintf("提交失败(请求 serve): %v", errText(err)), true
	}
	if status < 200 || status >= 300 {
		return apiErrText("提交", status, respBody), true
	}
	var r submitResponse
	if err := json.Unmarshal(respBody, &r); err != nil {
		return "提交响应解析失败: " + err.Error(), true
	}
	// 票 09/D16:submit 结果出 URL(产品输出,允许);页面路由 /s/{id}。
	// 列出全部候选地址由用户挑,候选链接不再逐个列(审核页里就能进,
	// 3×N 条链接只会淹没对话)。
	var b strings.Builder
	fmt.Fprintf(&b, "已提交:id=%s 状态=%s 候选数=%d\n来源项目: %s\n",
		r.ID, statusText(r.Status), len(r.Variants), projectName(project.Name))
	s.reviewLinks(&b, lk, "/s/"+r.ID)
	if len(r.Variants) > 0 {
		b.WriteString("候选:\n")
		for _, v := range r.Variants {
			if v.Label != "" {
				fmt.Fprintf(&b, "  [%d] %s\n", v.Seq, v.Label)
			} else {
				fmt.Fprintf(&b, "  [%d]\n", v.Seq)
			}
		}
	}
	b.WriteString(s.submitLinkInstruction(r.ID))
	return b.String(), false
}

// variantContent 把候选参数变成 (内容字节, kind):html 内联直用;path 按扩展名读本地文件。
func variantContent(v variantArg) ([]byte, string, error) {
	switch {
	case v.HTML != "" && v.Path != "":
		return nil, "", errors.New("html 与 path 只能二选一")
	case v.HTML != "":
		if len(v.HTML) > maxFileBytes {
			return nil, "", errors.New("内联 html 超过 20MB 上限")
		}
		return []byte(v.HTML), "html", nil
	case v.Path != "":
		data, err := os.ReadFile(v.Path)
		if err != nil {
			return nil, "", err
		}
		if len(data) > maxFileBytes {
			return nil, "", errors.New("文件超过 20MB 上限")
		}
		switch strings.ToLower(filepath.Ext(v.Path)) {
		case ".html", ".htm":
			return data, "html", nil
		case ".zip":
			return data, "zip", nil
		default:
			return nil, "", fmt.Errorf("不支持的文件类型 %q(仅 .html/.htm/.zip)", filepath.Ext(v.Path))
		}
	default:
		return nil, "", errors.New("需要 html(内联)或 path(本地文件)之一")
	}
}

// ---- mockit_get_review / mockit_list ----

// getReviewArgs 票 09:wait 可选(0~600 秒),指针区分未携带与 0。
type getReviewArgs struct {
	ID   string `json:"id"`
	Wait *int   `json:"wait"`
}

// maxWaitSeconds get_review 等待上限(秒),与 serve 详情 API 同口径。
const maxWaitSeconds = 600

// waitHTTPMargin 带 wait 的调用在 wait 之上追加的 HTTP 超时余量:serve 至多
// 挂 wait 秒即返回,余量覆盖调度与传输开销。
const waitHTTPMargin = 10 * time.Second

// waitHTTPClient 供带 wait 的长轮询 get_review:无固定 Timeout——超时由
// 每次调用的 ctx deadline(wait + 余量)决定,不受共享 httpc 固定超时
// (生产 60 秒)卡死;复用 DefaultTransport 连接池。
var waitHTTPClient = &http.Client{}

type variantBrief struct {
	Seq   int    `json:"seq"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
}

// submissionJSON 同时承接详情与列表条目(列表为简列,缺省字段零值)。
type submissionJSON struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	ProjectKey    string         `json:"project_key"`
	ProjectName   string         `json:"project_name"`
	Status        string         `json:"status"`
	Decision      string         `json:"decision"`
	ChosenVariant any            `json:"chosen_variant"`
	NeedsChanges  bool           `json:"needs_changes"`
	Comment       string         `json:"comment"`
	Variants      []variantBrief `json:"variants"`
}

// chosenSeq 提交裁决指向的候选序号:choose 取 chosen_variant;approve 视为
// 唯一候选 seq=1;reject/未裁决返回 0。
func chosenSeq(d submissionJSON) int {
	switch d.Decision {
	case "approve":
		return 1
	case "choose":
		if n, ok := d.ChosenVariant.(float64); ok {
			return int(n)
		}
	}
	return 0
}

// chosenLabel 选中候选的标签(从候选清单里找;approve 视为 seq=1)。
func chosenLabel(d submissionJSON) string {
	seq := chosenSeq(d)
	if seq < 1 {
		return ""
	}
	for _, v := range d.Variants {
		if v.Seq == seq {
			return v.Label
		}
	}
	return ""
}

type listArgs struct {
	Status string `json:"status"`
	Limit  int    `json:"limit"`
	All    bool   `json:"all"`
}

func projectName(name string) string {
	if name == "" {
		return "未知项目"
	}
	return name
}

func (s *server) toolGetReview(ctx context.Context, raw json.RawMessage) (string, bool) {
	var a getReviewArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "参数解析失败: " + err.Error(), true
	}
	if strings.TrimSpace(a.ID) == "" {
		return "id 不能为空", true
	}
	path := "/api/submissions/" + url.PathEscape(a.ID)
	get := s.apiGet
	if a.Wait != nil {
		if *a.Wait < 0 || *a.Wait > maxWaitSeconds {
			return fmt.Sprintf("wait 无效:须为 0~600 的整数秒,得 %d", *a.Wait), true
		}
		path += "?wait=" + strconv.Itoa(*a.Wait)
		// HTTP 超时按本次 wait 放宽(wait + 余量),不被共享 httpc 的
		// 固定超时(生产 60 秒)卡死;ctx 仍随调用下发,取消即中断。
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*a.Wait)*time.Second+waitHTTPMargin)
		defer cancel()
		get = s.apiGetLong
	}
	lk, err := s.resolveLock()
	if err != nil {
		return err.Error(), true
	}
	status, body, err := get(ctx, apiBase(lk), path)
	if err != nil {
		return fmt.Sprintf("查询失败(请求 serve): %v", errText(err)), true
	}
	if status < 200 || status >= 300 {
		return apiErrText("查询", status, body), true
	}
	var d submissionJSON
	if err := json.Unmarshal(body, &d); err != nil {
		return "详情响应解析失败: " + err.Error(), true
	}
	return s.renderReview(d, lk), false
}

// renderReview 渲染 get_review 的详情文本。待审时附全部审核链接和
// get_review 专用转告要求;已审结果与 mockit_get_review 完全一致,
// 供 CLI wait 复用,避免两处文案漂移。
func (s *server) renderReview(d submissionJSON, lk *lifecycle.Lock) string {
	var b strings.Builder
	project := s.project()
	if d.ProjectKey != "" && project.Key != "" && d.ProjectKey != project.Key {
		fmt.Fprintf(&b, "⚠ 此提交来自项目「%s」,不是当前项目「%s」,请确认 id 没取错\n",
			projectName(d.ProjectName), projectName(project.Name))
	}
	fmt.Fprintf(&b, "提交 %s《%s》\n", d.ID, d.Title)
	fmt.Fprintf(&b, "来源项目: %s\n", projectName(d.ProjectName))
	fmt.Fprintf(&b, "状态: %s\n", statusText(d.Status))
	switch {
	case d.Decision == "":
		b.WriteString("裁决: (未裁决)\n")
	case d.NeedsChanges:
		// 改后再审:方向已定但须按批注修改;用一句人话写清指向,agent 不至于
		// 误读成"已通过,直接实现"
		fmt.Fprintf(&b, "裁决: 改后再审(方向定为候选 %d·%s)\n", chosenSeq(d), chosenLabel(d))
	case d.Decision == "choose" && d.ChosenVariant != nil:
		fmt.Fprintf(&b, "裁决: choose(选中候选 %v)\n", d.ChosenVariant)
	default:
		fmt.Fprintf(&b, "裁决: %s\n", d.Decision)
	}
	if d.Comment == "" {
		b.WriteString("批注: (无)\n")
	} else {
		fmt.Fprintf(&b, "批注: %s\n", d.Comment)
	}
	if len(d.Variants) > 0 {
		parts := make([]string, len(d.Variants))
		for i, v := range d.Variants {
			parts[i] = fmt.Sprintf("[%d] %s(%s)", v.Seq, v.Label, v.Kind)
		}
		fmt.Fprintf(&b, "候选: %s\n", strings.Join(parts, " "))
	}
	// 下一步:让 agent 不可能误解动作。待审不加(还没裁,谈不上下一步)。
	switch {
	case d.Status != "reviewed":
		// 待审:不加下一步
	case d.NeedsChanges:
		fmt.Fprintf(&b, "下一步: 以候选 %d 为基础按批注修改,改完用 mockit_submit 重新提交(previous_id 填 %s),先不要开始正式实现\n", chosenSeq(d), d.ID)
	case d.Decision == "approve" || d.Decision == "choose":
		seq := chosenSeq(d)
		if d.Comment != "" {
			fmt.Fprintf(&b, "下一步: 按候选 %d 实现;批注里的补充一并处理\n", seq)
		} else {
			fmt.Fprintf(&b, "下一步: 按候选 %d 实现\n", seq)
		}
	case d.Decision == "reject":
		fmt.Fprintf(&b, "下一步: 按批注重做候选,重新提交(previous_id 填 %s)\n", d.ID)
	}
	if d.Status == "pending" {
		b.WriteString("\n")
		s.reviewLinks(&b, lk, "/s/"+d.ID)
		b.WriteString(getReviewLinkInstruction)
	}
	return b.String()
}

func (s *server) toolList(ctx context.Context, raw json.RawMessage) (string, bool) {
	var a listArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "参数解析失败: " + err.Error(), true
	}
	lk, err := s.resolveLock()
	if err != nil {
		return err.Error(), true
	}
	q := url.Values{}
	project := s.project()
	if st := strings.TrimSpace(a.Status); st != "" {
		q.Set("status", st)
	}
	if !a.All && project.Key != "" {
		q.Set("project", project.Key)
	}
	if a.Limit > 0 {
		q.Set("limit", strconv.Itoa(a.Limit))
	}
	path := "/api/submissions"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	status, body, err := s.apiGet(ctx, apiBase(lk), path)
	if err != nil {
		return fmt.Sprintf("查询失败(请求 serve): %v", errText(err)), true
	}
	if status < 200 || status >= 300 {
		return apiErrText("查询", status, body), true
	}
	// server 列表契约是裸数组(internal/server/api_test.go TestList 定案,
	// web 页同按裸数组消费),直接解码数组,勿包 {items} 外壳。
	var items []submissionJSON
	if err := json.Unmarshal(body, &items); err != nil {
		return "列表响应解析失败: " + err.Error(), true
	}
	if len(items) == 0 {
		return "暂无提交", false
	}
	var b strings.Builder
	fmt.Fprintf(&b, "共 %d 条:\n", len(items))
	for _, it := range items {
		if a.All {
			fmt.Fprintf(&b, "- %s [%s] %s 〔项目: %s〕\n", it.ID, statusText(it.Status), it.Title, projectName(it.ProjectName))
		} else {
			fmt.Fprintf(&b, "- %s [%s] %s\n", it.ID, statusText(it.Status), it.Title)
		}
	}
	return b.String(), false
}
