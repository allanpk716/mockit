package server

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mockit/internal/store"

	_ "modernc.org/sqlite" // 直连 mockit.db 造环(测试注入)
)

// ---- 测试脚手架 ----

// newTestServer 起 httptest 层 server(不经绑定循环/lock/信号,纯 handler 面)。
func newTestServer(t *testing.T) (*httptest.Server, *Server, string) {
	t.Helper()
	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := newServer(dataDir, st, "test-token", log.New(io.Discard, "", 0))
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s, dataDir
}

func postJSON(t *testing.T, ts *httptest.Server, path string, body any) *http.Response {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal 请求体: %v", err)
	}
	resp, err := ts.Client().Post(ts.URL+path, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

// postJSONHeader 同 postJSON,附加请求头(shutdown token 用)。
func postJSONHeader(t *testing.T, ts *httptest.Server, path string, body any, header, value string) *http.Response {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal 请求体: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(header, value)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

func get(t *testing.T, ts *httptest.Server, path string) *http.Response {
	t.Helper()
	resp, err := ts.Client().Get(ts.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

func drain(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读响应体: %v", err)
	}
	return b
}

func decodeJSON(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	b := drain(t, resp)
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("解析 JSON %q: %v", b, err)
	}
}

// noRedirectClient 不跟随重定向的 client(目录穿越测试:301 也是拒绝的一种形态)。
func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ---- 外部 JSON 契约形状 ----

type variantIn struct {
	Label      string `json:"label"`
	Kind       string `json:"kind"`
	ContentB64 string `json:"content_b64"`
}

type submitIn struct {
	Title       string      `json:"title"`
	Note        string      `json:"note"`
	ProjectKey  string      `json:"project_key"`
	ProjectName string      `json:"project_name"`
	PreviousID  string      `json:"previous_id"`
	Variants    []variantIn `json:"variants"`
}

type variantOut struct {
	Seq     int    `json:"seq"`
	Label   string `json:"label"`
	Kind    string `json:"kind"`
	Entry   string `json:"entry"`
	Cleaned bool   `json:"cleaned"`
}

type detailOut struct {
	ID            string       `json:"id"`
	Title         string       `json:"title"`
	Note          string       `json:"note"`
	ProjectKey    string       `json:"project_key"`
	ProjectName   string       `json:"project_name"`
	Status        string       `json:"status"`
	Decision      string       `json:"decision"`
	ChosenVariant int          `json:"chosen_variant"`
	PreviousID    string       `json:"previous_id"`
	NeedsChanges  bool         `json:"needs_changes"`
	Comment       string       `json:"comment"`
	CreatedAt     int64        `json:"created_at"`
	ReviewedAt    int64        `json:"reviewed_at"`
	Pinned        bool         `json:"pinned"`
	FilesDeleted  bool         `json:"files_deleted"`
	Variants      []variantOut `json:"variants"`
}

type reviewIn struct {
	ID           string `json:"id"`
	Decision     string `json:"decision"`
	Variant      *int   `json:"variant"`
	NeedsChanges bool   `json:"needs_changes"`
	Comment      string `json:"comment"`
}

type pinIn struct {
	ID     string `json:"id"`
	Pinned bool   `json:"pinned"`
}

// ---- zip 构造 ----

type zEntry struct {
	name   string
	data   []byte
	mode   os.FileMode // 0 → 默认 0644
	method uint16      // zip.Store=0 / zip.Deflate=8
}

func buildZip(t *testing.T, ents []zEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range ents {
		hdr := &zip.FileHeader{Name: e.name, Method: e.method}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("写 zip 条目 %s: %v", e.name, err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatalf("写 zip 条目 %s 内容: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("收尾 zip: %v", err)
	}
	return buf.Bytes()
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func htmlVariant(label, content string) variantIn {
	return variantIn{Label: label, Kind: store.KindHTML, ContentB64: b64([]byte(content))}
}

// mustSubmit 提交一组候选,返回新提交 id。
func mustSubmit(t *testing.T, ts *httptest.Server, variants ...variantIn) string {
	t.Helper()
	in := submitIn{Title: "测试提交", Variants: variants}
	resp := postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("提交应 201,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	return d.ID
}

// ---- 提交管道 ----

func TestSubmitHTMLFullChain(t *testing.T) {
	ts, _, dataDir := newTestServer(t)
	html := "<!doctype html><html><body><h1>方案A</h1></body></html>"
	in := submitIn{
		Title: "登录页改版",
		Note:  "两个方案对比",
		Variants: []variantIn{
			htmlVariant("A", html),
			htmlVariant("B", "<p>B</p>"),
		},
	}
	resp := postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("提交应 201,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)

	if len(d.ID) != 6 {
		t.Fatalf("id 应 6 位,得 %q", d.ID)
	}
	if d.Status != store.StatusPending {
		t.Fatalf("新提交应 pending,得 %q", d.Status)
	}
	if d.Title != "登录页改版" || d.Note != "两个方案对比" {
		t.Fatalf("title/note 回显错: %+v", d)
	}
	if len(d.Variants) != 2 {
		t.Fatalf("应 2 候选,得 %d", len(d.Variants))
	}
	v0 := d.Variants[0]
	if v0.Seq != 1 || v0.Label != "A" || v0.Kind != store.KindHTML || v0.Entry != "index.html" || v0.Cleaned {
		t.Fatalf("候选 1 形状错: %+v", v0)
	}

	// 落盘:index.html 落盘;note 入库不再落盘(note.txt 边车废弃,
	// 留档语义:note 随记录留档 90 天,不被 14 天文件清理连带删除)
	got, err := os.ReadFile(filepath.Join(dataDir, d.ID, "v1", "index.html"))
	if err != nil {
		t.Fatalf("v1 未落盘: %v", err)
	}
	if string(got) != html {
		t.Fatalf("v1 内容错: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, d.ID, "v2", "index.html")); err != nil {
		t.Fatalf("v2 未落盘: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, d.ID, "note.txt")); !os.IsNotExist(err) {
		t.Fatalf("note 应入库,note.txt 不应再落盘(stat err=%v)", err)
	}

	// detail 可读
	resp = get(t, ts, "/api/submissions/"+d.ID)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("detail 应 200,得 %d", resp.StatusCode)
	}
	var d2 detailOut
	decodeJSON(t, resp, &d2)
	if d2.ID != d.ID || d2.Note != "两个方案对比" || len(d2.Variants) != 2 {
		t.Fatalf("detail 形状错: %+v", d2)
	}

	// raw 可取
	rawResp := get(t, ts, "/raw/"+d.ID+"/1/index.html")
	if rawResp.StatusCode != http.StatusOK {
		t.Fatalf("raw 应 200,得 %d", rawResp.StatusCode)
	}
	if string(drain(t, rawResp)) != html {
		t.Fatalf("raw 内容错")
	}
}

func TestSubmitAndListProjectFields(t *testing.T) {
	ts, _, _ := newTestServer(t)
	withProject := submitIn{
		Title:       "带来源",
		ProjectKey:  "proj/a",
		ProjectName: "甲",
		Variants:    []variantIn{htmlVariant("A", "a")},
	}
	resp := postJSON(t, ts, "/api/submissions", withProject)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("带来源提交应 201,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var withOut detailOut
	decodeJSON(t, resp, &withOut)
	if withOut.ProjectKey != "proj/a" || withOut.ProjectName != "甲" {
		t.Fatalf("来源项目回显错: %+v", withOut)
	}

	legacy := submitIn{Title: "旧 MCP", Variants: []variantIn{htmlVariant("A", "a")}}
	var legacyOut detailOut
	decodeJSON(t, postJSON(t, ts, "/api/submissions", legacy), &legacyOut)
	if legacyOut.ProjectKey != "" || legacyOut.ProjectName != "" {
		t.Fatalf("旧 MCP 不传来源应得空串: %+v", legacyOut)
	}

	var detail detailOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+withOut.ID), &detail)
	if detail.ProjectKey != "proj/a" || detail.ProjectName != "甲" {
		t.Fatalf("详情来源项目错: %+v", detail)
	}

	var list []detailOut
	decodeJSON(t, get(t, ts, "/api/submissions?project=proj/a"), &list)
	if len(list) != 1 || list[0].ID != withOut.ID {
		t.Fatalf("project 过滤错: %+v", list)
	}
	decodeJSON(t, get(t, ts, "/api/submissions?project=proj/b"), &list)
	if len(list) != 0 {
		t.Fatalf("未知 project 应为空,得 %+v", list)
	}
	decodeJSON(t, get(t, ts, "/api/submissions"), &list)
	if len(list) != 2 {
		t.Fatalf("不传 project 应不过滤,得 %d 条", len(list))
	}
}

// TestNoteServedFromDB note 以库值为准:即使提交目录里残留一份内容
// 过期的 note.txt 边车,API 也只回库值(新数据全走库,文件值不可信)。
func TestNoteServedFromDB(t *testing.T) {
	ts, _, dataDir := newTestServer(t)
	in := submitIn{Title: "带备注", Note: "库里的新备注", Variants: []variantIn{htmlVariant("A", "a")}}
	resp := postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("提交应 201,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)

	if err := os.WriteFile(filepath.Join(dataDir, d.ID, "note.txt"), []byte("过期的文件值"), 0o644); err != nil {
		t.Fatal(err)
	}
	var d2 detailOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+d.ID), &d2)
	if d2.Note != "库里的新备注" {
		t.Fatalf("note 应读库值 %q,得 %q", "库里的新备注", d2.Note)
	}
}

// TestLegacyNoteTxtCompat 存量兼容:note 入库改造前的老数据只有
// <data>/{id}/note.txt(库值为空),库空且文件存在时仍读文件,存量不丢。
func TestLegacyNoteTxtCompat(t *testing.T) {
	ts, _, dataDir := newTestServer(t)
	in := submitIn{Title: "存量形态", Variants: []variantIn{htmlVariant("A", "a")}}
	resp := postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("提交应 201,得 %d", resp.StatusCode)
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	if err := os.WriteFile(filepath.Join(dataDir, d.ID, "note.txt"), []byte("存量备注"), 0o644); err != nil {
		t.Fatal(err)
	}
	var d2 detailOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+d.ID), &d2)
	if d2.Note != "存量备注" {
		t.Fatalf("库值空时应兼容读 note.txt,得 %q", d2.Note)
	}
}

func TestSubmitZipFullChain(t *testing.T) {
	ts, _, dataDir := newTestServer(t)
	zb := buildZip(t, []zEntry{
		{name: "index.html", data: []byte(`<link rel="stylesheet" href="assets/style.css">hi`)},
		{name: "assets/style.css", data: []byte("body{color:red}")},
	})
	in := submitIn{
		Title:    "zip 方案",
		Variants: []variantIn{{Label: "Z", Kind: store.KindZip, ContentB64: b64(zb)}},
	}
	resp := postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("提交应 201,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	if d.Variants[0].Kind != store.KindZip {
		t.Fatalf("kind 应 zip: %+v", d.Variants[0])
	}

	// 落盘形状
	if b, err := os.ReadFile(filepath.Join(dataDir, d.ID, "v1", "index.html")); err != nil || !strings.Contains(string(b), "style.css") {
		t.Fatalf("zip index.html 落盘错: %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(dataDir, d.ID, "v1", "assets", "style.css")); err != nil || string(b) != "body{color:red}" {
		t.Fatalf("zip assets/style.css 落盘错: %q, %v", b, err)
	}

	// raw 可取:入口与子路径
	r1 := get(t, ts, "/raw/"+d.ID+"/1/index.html")
	if r1.StatusCode != http.StatusOK || !strings.Contains(string(drain(t, r1)), "style.css") {
		t.Fatalf("raw index.html 错")
	}
	r2 := get(t, ts, "/raw/"+d.ID+"/1/assets/style.css")
	if r2.StatusCode != http.StatusOK || string(drain(t, r2)) != "body{color:red}" {
		t.Fatalf("raw assets/style.css 错")
	}
}

func TestSubmitZIPRejections(t *testing.T) {
	ts, _, dataDir := newTestServer(t)
	okIdx := zEntry{name: "index.html", data: []byte("ok")}
	cases := []struct {
		name string
		ents []zEntry
	}{
		{"缺根 index.html", []zEntry{{name: "other.html", data: []byte("x")}}},
		{".. 上跳条目", []zEntry{okIdx, {name: "../evil.txt", data: []byte("evil")}}},
		{"嵌套 .. 上跳条目", []zEntry{okIdx, {name: "a/../../evil2.txt", data: []byte("evil")}}},
		{"绝对路径条目", []zEntry{okIdx, {name: "/abs.txt", data: []byte("abs")}}},
		{"符号链接条目", []zEntry{okIdx, {name: "lnk", data: []byte("../secret"), mode: os.ModeSymlink | 0o777}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			zb := buildZip(t, tc.ents)
			in := submitIn{
				Title:    "坏 zip",
				Variants: []variantIn{{Kind: store.KindZip, ContentB64: b64(zb)}},
			}
			resp := postJSON(t, ts, "/api/submissions", in)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("应 400 拒,得 %d: %s", resp.StatusCode, drain(t, resp))
			}
			drain(t, resp)
		})
	}
	// 穿越条目不得落盘到 dataDir 根
	for _, evil := range []string{"evil.txt", "evil2.txt", "abs.txt"} {
		if _, err := os.Stat(filepath.Join(dataDir, evil)); err == nil {
			t.Fatalf("穿越文件 %s 落盘了", evil)
		}
	}
}

func TestSubmitZipTooLarge(t *testing.T) {
	ts, _, _ := newTestServer(t)
	zb := buildZip(t, []zEntry{
		{name: "index.html", data: make([]byte, maxZipBytes+1), method: zip.Store},
	})
	in := submitIn{
		Title:    "超大 zip",
		Variants: []variantIn{{Kind: store.KindZip, ContentB64: b64(zb)}},
	}
	resp := postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("超 20MB 应 400,得 %d", resp.StatusCode)
	}
	drain(t, resp)
}

func TestSubmitVariantCount(t *testing.T) {
	ts, _, dataDir := newTestServer(t)

	// 0 候选拒
	resp := postJSON(t, ts, "/api/submissions", submitIn{Title: "空", Variants: nil})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("0 候选应 400,得 %d", resp.StatusCode)
	}
	drain(t, resp)

	// 7 候选拒
	var seven []variantIn
	for i := 0; i < 7; i++ {
		seven = append(seven, htmlVariant(fmt.Sprintf("V%d", i+1), "x"))
	}
	resp = postJSON(t, ts, "/api/submissions", submitIn{Title: "七个", Variants: seven})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("7 候选应 400,得 %d", resp.StatusCode)
	}
	drain(t, resp)

	// 6 候选过(上限)
	id := mustSubmit(t, ts, seven[:6]...)
	if _, err := os.Stat(filepath.Join(dataDir, id, "v6", "index.html")); err != nil {
		t.Fatalf("v6 未落盘: %v", err)
	}
}

func TestReviewFlows(t *testing.T) {
	ts, _, _ := newTestServer(t)

	// approve
	idA := mustSubmit(t, ts, htmlVariant("A", "a"), htmlVariant("B", "b"))
	resp := postJSON(t, ts, "/api/review", reviewIn{ID: idA, Decision: store.DecisionApprove, Comment: "可以"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve 应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	if d.Status != store.StatusReviewed || d.Decision != store.DecisionApprove || d.Comment != "可以" || d.ReviewedAt == 0 {
		t.Fatalf("approve 后形状错: %+v", d)
	}

	// 重复裁决拒(409)
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idA, Decision: store.DecisionReject})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("重复裁决应 409,得 %d", resp.StatusCode)
	}
	drain(t, resp)

	// detail 已审形状
	resp = get(t, ts, "/api/submissions/"+idA)
	var d2 detailOut
	decodeJSON(t, resp, &d2)
	if d2.Status != store.StatusReviewed || d2.Decision != store.DecisionApprove {
		t.Fatalf("detail 已审形状错: %+v", d2)
	}

	// reject
	idB := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idB, Decision: store.DecisionReject, Comment: "不行"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reject 应 200,得 %d", resp.StatusCode)
	}
	drain(t, resp)

	// choose 成功(选 2 号)
	idC := mustSubmit(t, ts, htmlVariant("A", "a"), htmlVariant("B", "b"), htmlVariant("C", "c"))
	two := 2
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idC, Decision: store.DecisionChoose, Variant: &two})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("choose 应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var dC detailOut
	decodeJSON(t, resp, &dC)
	if dC.Decision != store.DecisionChoose || dC.ChosenVariant != 2 {
		t.Fatalf("choose 形状错: %+v", dC)
	}

	// choose 坏 seq 拒
	idD := mustSubmit(t, ts, htmlVariant("A", "a"))
	bad := 99
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idD, Decision: store.DecisionChoose, Variant: &bad})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("choose 坏 seq 应 400,得 %d", resp.StatusCode)
	}
	drain(t, resp)

	// choose 缺 variant 拒
	idE := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idE, Decision: store.DecisionChoose})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("choose 缺 variant 应 400,得 %d", resp.StatusCode)
	}
	drain(t, resp)

	// 无效 decision 拒
	idF := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idF, Decision: "maybe"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("无效 decision 应 400,得 %d", resp.StatusCode)
	}
	drain(t, resp)

	// 不存在 id 拒
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: "zzzzzz", Decision: store.DecisionApprove})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("不存在 id 应 404,得 %d", resp.StatusCode)
	}
	drain(t, resp)
}

// TestReviewCommentRules 票 06:裁决批注规则加严——打回必填(去空白后非空),
// 所有裁决批注上限 2000 字(按字符计,非字节);违反 400 且错误文本明确,
// 其余裁决语义不变。
func TestReviewCommentRules(t *testing.T) {
	ts, _, _ := newTestServer(t)

	// 打回:空批注 / 纯空白批注 → 400
	for name, comment := range map[string]string{
		"空批注":   "",
		"纯空白批注": " \n\t ",
	} {
		id := mustSubmit(t, ts, htmlVariant("A", "a"))
		resp := postJSON(t, ts, "/api/review", reviewIn{ID: id, Decision: store.DecisionReject, Comment: comment})
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("打回 %s 应 400,得 %d: %s", name, resp.StatusCode, drain(t, resp))
		}
		var e map[string]string
		decodeJSON(t, resp, &e)
		if !strings.Contains(e["error"], "批注") {
			t.Fatalf("打回 %s 错误文本应提到批注,得 %q", name, e["error"])
		}
		// 打回被拒后提交仍是待审,可以补批注重裁
		var d detailOut
		decodeJSON(t, get(t, ts, "/api/submissions/"+id), &d)
		if d.Status != store.StatusPending {
			t.Fatalf("打回被拒后应仍待审,得 %q", d.Status)
		}
	}

	// 打回:2001 字(中文,按字符计非字节)→ 400
	id := mustSubmit(t, ts, htmlVariant("A", "a"))
	tooLong := strings.Repeat("改", 2001)
	resp := postJSON(t, ts, "/api/review", reviewIn{ID: id, Decision: store.DecisionReject, Comment: tooLong})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("打回 2001 字应 400,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var e map[string]string
	decodeJSON(t, resp, &e)
	if !strings.Contains(e["error"], "批注") {
		t.Fatalf("超长错误文本应提到批注,得 %q", e["error"])
	}

	// 打回:恰好 2000 字中文 → 200,批注原样可取
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: id, Decision: store.DecisionReject, Comment: strings.Repeat("改", 2000)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("打回 2000 字应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	if d.Decision != store.DecisionReject || len([]rune(d.Comment)) != 2000 {
		t.Fatalf("打回 2000 字形状错: decision=%s commentRunes=%d", d.Decision, len([]rune(d.Comment)))
	}

	// 上限对任何裁决生效:通过 2001 字 → 400
	idB := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idB, Decision: store.DecisionApprove, Comment: strings.Repeat("好", 2001)})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("通过 2001 字应 400,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	drain(t, resp)

	// 选中 2000 字 → 200;通过/选中不写批注 → 200
	idC := mustSubmit(t, ts, htmlVariant("A", "a"), htmlVariant("B", "b"))
	one := 1
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idC, Decision: store.DecisionChoose, Variant: &one, Comment: strings.Repeat("选", 2000)})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("选中 2000 字应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	drain(t, resp)
	idD := mustSubmit(t, ts, htmlVariant("A", "a"), htmlVariant("B", "b"))
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idD, Decision: store.DecisionChoose, Variant: &one})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("选中不写批注应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	drain(t, resp)
	idE := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idE, Decision: store.DecisionApprove})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("通过不写批注应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	drain(t, resp)
}

func TestPinToggle(t *testing.T) {
	ts, _, _ := newTestServer(t)
	id := mustSubmit(t, ts, htmlVariant("A", "a"))

	resp := postJSON(t, ts, "/api/pin", pinIn{ID: id, Pinned: true})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pin 应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	if !d.Pinned {
		t.Fatalf("pin 后应 true")
	}

	resp = postJSON(t, ts, "/api/pin", pinIn{ID: id, Pinned: false})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unpin 应 200,得 %d", resp.StatusCode)
	}
	decodeJSON(t, resp, &d)
	if d.Pinned {
		t.Fatalf("unpin 后应 false")
	}

	resp = postJSON(t, ts, "/api/pin", pinIn{ID: "zzzzzz", Pinned: true})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("pin 不存在应 404,得 %d", resp.StatusCode)
	}
	drain(t, resp)
}

func TestRawTraversalReject(t *testing.T) {
	ts, _, dataDir := newTestServer(t)
	id := mustSubmit(t, ts, htmlVariant("A", "a"))

	const secret = "TOPSECRET-9f8e7d6c"
	if err := os.WriteFile(filepath.Join(dataDir, "secret.txt"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, id, "secret.txt"), []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}

	client := noRedirectClient()
	cases := []string{
		"/raw/" + id + "/1/../../secret.txt", // 两级上跳(ServeMux 清洗路径)
		"/raw/" + id + "/1/..%2fsecret.txt",  // 编码一级上跳
		"/raw/" + id + "/1/%2e%2e/%2e%2e/secret.txt",
		"/raw/" + id + "/1/..%5csecret.txt",      // 反斜杠一级上跳(Windows 真实向量)
		"/raw/" + id + "/1/..%5c..%5csecret.txt", // 反斜杠两级上跳
	}
	for _, path := range cases {
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatalf("%s 不应 200", path)
		}
		if strings.Contains(string(body), secret) {
			t.Fatalf("%s 泄露了秘密内容", path)
		}
	}
}

func TestPing(t *testing.T) {
	ts, _, _ := newTestServer(t)
	resp := get(t, ts, "/ping")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ping 应 200,得 %d", resp.StatusCode)
	}
	var pj map[string]string
	decodeJSON(t, resp, &pj)
	if pj["version"] != Version {
		t.Fatalf("ping 版本错: %q(应等于常量 %s)", pj["version"], Version)
	}
}

func TestList(t *testing.T) {
	ts, _, _ := newTestServer(t)
	idA := mustSubmit(t, ts, htmlVariant("A", "a"), htmlVariant("B", "b"))
	idB := mustSubmit(t, ts, htmlVariant("C", "c"))
	if resp := postJSON(t, ts, "/api/review", reviewIn{ID: idA, Decision: store.DecisionApprove}); resp.StatusCode != http.StatusOK {
		t.Fatalf("review 失败: %d", resp.StatusCode)
	} else {
		drain(t, resp)
	}

	// 全量
	var list []detailOut
	decodeJSON(t, get(t, ts, "/api/submissions"), &list)
	if len(list) != 2 {
		t.Fatalf("应 2 条,得 %d", len(list))
	}
	if list[0].ID != idB {
		t.Fatalf("待审应在前: %s vs %s", list[0].ID, idB)
	}

	// status 过滤
	decodeJSON(t, get(t, ts, "/api/submissions?status=pending"), &list)
	if len(list) != 1 || list[0].ID != idB {
		t.Fatalf("pending 过滤错: %+v", list)
	}
	decodeJSON(t, get(t, ts, "/api/submissions?status=reviewed"), &list)
	if len(list) != 1 || list[0].ID != idA {
		t.Fatalf("reviewed 过滤错: %+v", list)
	}

	// limit
	decodeJSON(t, get(t, ts, "/api/submissions?limit=1"), &list)
	if len(list) != 1 || list[0].ID != idB {
		t.Fatalf("limit=1 错: %+v", list)
	}

	// 坏 limit
	if resp := get(t, ts, "/api/submissions?limit=abc"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("坏 limit 应 400,得 %d", resp.StatusCode)
	} else {
		drain(t, resp)
	}
}

func TestDetailAndInputErrors(t *testing.T) {
	ts, _, _ := newTestServer(t)

	// 不存在
	if resp := get(t, ts, "/api/submissions/zzzzzz"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("detail 不存在应 404,得 %d", resp.StatusCode)
	} else {
		drain(t, resp)
	}

	// 坏 JSON body
	resp, err := ts.Client().Post(ts.URL+"/api/submissions", "application/json", strings.NewReader("{not json"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("坏 JSON 应 400,得 %d", resp.StatusCode)
	}
	drain(t, resp)

	// 未知 kind
	in := submitIn{Title: "x", Variants: []variantIn{{Kind: "pdf", ContentB64: b64([]byte("x"))}}}
	if resp := postJSON(t, ts, "/api/submissions", in); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("未知 kind 应 400,得 %d", resp.StatusCode)
	} else {
		drain(t, resp)
	}

	// 坏 base64
	in = submitIn{Title: "x", Variants: []variantIn{{Kind: store.KindHTML, ContentB64: "!!!"}}}
	if resp := postJSON(t, ts, "/api/submissions", in); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("坏 base64 应 400,得 %d", resp.StatusCode)
	} else {
		drain(t, resp)
	}

	// 不是 zip 的 zip
	in = submitIn{Title: "x", Variants: []variantIn{{Kind: store.KindZip, ContentB64: b64([]byte("not a zip"))}}}
	if resp := postJSON(t, ts, "/api/submissions", in); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("坏 zip 应 400,得 %d", resp.StatusCode)
	} else {
		drain(t, resp)
	}
}

func TestFilesDeletedCleaned(t *testing.T) {
	ts, s, dataDir := newTestServer(t)
	id := mustSubmit(t, ts, htmlVariant("A", "a"), htmlVariant("B", "b"))

	if err := s.store.MarkFilesDeleted(id); err != nil {
		t.Fatalf("MarkFilesDeleted: %v", err)
	}
	var d detailOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+id), &d)
	if !d.FilesDeleted {
		t.Fatal("files_deleted 应 true")
	}
	for _, v := range d.Variants {
		if v.Cleaned {
			t.Fatalf("候选 %d 目录仍在磁盘,不应标 cleaned", v.Seq)
		}
	}
	// 模拟页面清理:删掉 v1、保留 v2(如 choose 2 的保留语义)
	if err := os.RemoveAll(filepath.Join(dataDir, id, "v1")); err != nil {
		t.Fatalf("删 v1: %v", err)
	}
	decodeJSON(t, get(t, ts, "/api/submissions/"+id), &d)
	if !d.Variants[0].Cleaned {
		t.Error("目录已不在磁盘的候选应标 cleaned")
	}
	if d.Variants[1].Cleaned {
		t.Error("目录仍在磁盘的候选不应标 cleaned")
	}
	// 历史全删形态(旧版整目录清):所有候选都显示已清理
	if err := os.RemoveAll(filepath.Join(dataDir, id)); err != nil {
		t.Fatalf("删整目录: %v", err)
	}
	decodeJSON(t, get(t, ts, "/api/submissions/"+id), &d)
	for _, v := range d.Variants {
		if !v.Cleaned {
			t.Fatalf("历史整目录清后候选 %d 应显示已清理", v.Seq)
		}
	}
}

func TestPages(t *testing.T) {
	ts, _, _ := newTestServer(t)
	id := mustSubmit(t, ts, htmlVariant("A", "a"))

	for _, path := range []string{"/", "/s/" + id, "/s/" + id + "/v1"} {
		resp := get(t, ts, path)
		body := drain(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s 应 200,得 %d", path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("%s Content-Type 错: %q", path, ct)
		}
		if !strings.Contains(string(body), "mockit") {
			t.Fatalf("%s 应为 mockit 占位页", path)
		}
	}

	// n 非数字 / id 非法 → 404
	for _, path := range []string{"/s/" + id + "/vX", "/raw/" + id + "/X/index.html", "/s/BAD_ID/v1"} {
		if resp := get(t, ts, path); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s 应 404,得 %d", path, resp.StatusCode)
		} else {
			drain(t, resp)
		}
	}
}

func TestShutdownToken(t *testing.T) {
	ts, s, _ := newTestServer(t)

	// 无 header → 403
	resp := postJSON(t, ts, "/shutdown", map[string]any{})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("无 token 应 403,得 %d", resp.StatusCode)
	}
	drain(t, resp)
	select {
	case <-s.stop:
		t.Fatal("错 token 不应触发停止")
	default:
	}

	// 错 token → 403
	resp = postJSONHeader(t, ts, "/shutdown", map[string]any{}, "X-Mockit-Token", "wrong")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("错 token 应 403,得 %d", resp.StatusCode)
	}
	drain(t, resp)
	select {
	case <-s.stop:
		t.Fatal("错 token 不应触发停止")
	default:
	}

	// 对 token → 200 且触发停止
	resp = postJSONHeader(t, ts, "/shutdown", map[string]any{}, "X-Mockit-Token", "test-token")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("对 token 应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	drain(t, resp)
	select {
	case <-s.stop:
	case <-time.After(time.Second):
		t.Fatal("对 token 应触发停止")
	}
}

// TestReviewCommentTrimThenCount 评审修复:批注长度校验与落库同用去首尾
// 空白后的文本——2000 字中文外加首尾空白应 200(先前按未去空白原文
// 计数会误 400);去空白后仍超 2000 字才 400。
func TestReviewCommentTrimThenCount(t *testing.T) {
	ts, _, _ := newTestServer(t)

	id := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp := postJSON(t, ts, "/api/review", reviewIn{ID: id, Decision: store.DecisionReject, Comment: " \n\t" + strings.Repeat("改", 2000) + " \n\t"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("打回 2000 字+首尾空白应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	if want := strings.Repeat("改", 2000); d.Comment != want {
		t.Fatalf("落库批注应为去空白后的 2000 字原文,得 %d 字", len([]rune(d.Comment)))
	}

	idB := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idB, Decision: store.DecisionReject, Comment: "  " + strings.Repeat("改", 2001) + "  "})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("去空白后 2001 字仍应 400,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	drain(t, resp)
}

// ---- A:改后再审(needs_changes)----

// TestReviewNeedsChangesRules needs_changes 只允许挂在 approve/choose 上,
// 批注去空白后必填;输出 JSON 带同名字段。
func TestReviewNeedsChangesRules(t *testing.T) {
	ts, _, _ := newTestServer(t)

	// choose + needs_changes + 批注 → 200,decision 仍是 choose
	idC := mustSubmit(t, ts, htmlVariant("A", "a"), htmlVariant("B", "b"))
	two := 2
	resp := postJSON(t, ts, "/api/review", reviewIn{
		ID: idC, Decision: store.DecisionChoose, Variant: &two,
		NeedsChanges: true, Comment: "  手机端按钮太挤,改完再看一次  ",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("choose+needs_changes 应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	if !d.NeedsChanges || d.Decision != store.DecisionChoose || d.ChosenVariant != 2 {
		t.Fatalf("needs_changes 形状错: %+v", d)
	}
	if d.Comment != "手机端按钮太挤,改完再看一次" {
		t.Fatalf("批注应去空白落库,得 %q", d.Comment)
	}
	// 详情 API 同样带位
	decodeJSON(t, get(t, ts, "/api/submissions/"+idC), &d)
	if !d.NeedsChanges {
		t.Fatal("详情 API 应带 needs_changes=true")
	}

	// approve + needs_changes(单候选)→ 200
	idA := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{
		ID: idA, Decision: store.DecisionApprove, NeedsChanges: true, Comment: "改下文案",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve+needs_changes 应 200,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	decodeJSON(t, resp, &d)
	if !d.NeedsChanges || d.Decision != store.DecisionApprove {
		t.Fatalf("approve needs_changes 形状错: %+v", d)
	}

	// reject + needs_changes → 400(打回=没有方向)
	idR := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{
		ID: idR, Decision: store.DecisionReject, NeedsChanges: true, Comment: "不行",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("reject+needs_changes 应 400,得 %d", resp.StatusCode)
	}
	var e map[string]string
	decodeJSON(t, resp, &e)
	if !strings.Contains(e["error"], "needs_changes") {
		t.Fatalf("reject+needs_changes 错误应点明字段,得 %q", e["error"])
	}

	// 空批注 / 纯空白批注 → 400,固定文案
	for name, comment := range map[string]string{"空批注": "", "纯空白批注": " \n\t "} {
		id := mustSubmit(t, ts, htmlVariant("A", "a"))
		resp = postJSON(t, ts, "/api/review", reviewIn{
			ID: id, Decision: store.DecisionApprove, NeedsChanges: true, Comment: comment,
		})
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("needs_changes %s 应 400,得 %d", name, resp.StatusCode)
		}
		decodeJSON(t, resp, &e)
		if want := "改后再审必须写批注,说明要改什么"; e["error"] != want {
			t.Fatalf("needs_changes %s 错误文案 = %q,想 %q", name, e["error"], want)
		}
		// 被拒后仍是待审,可补批注重裁
		decodeJSON(t, get(t, ts, "/api/submissions/"+id), &d)
		if d.Status != store.StatusPending {
			t.Fatalf("被拒后应仍待审,得 %q", d.Status)
		}
	}

	// 409 优先:已审终态重复裁决,即便 needs_changes 组合非法也先报 409
	idD := mustSubmit(t, ts, htmlVariant("A", "a"))
	resp = postJSON(t, ts, "/api/review", reviewIn{ID: idD, Decision: store.DecisionApprove, Comment: "可以"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("先裁决应 200,得 %d", resp.StatusCode)
	}
	drain(t, resp)
	resp = postJSON(t, ts, "/api/review", reviewIn{
		ID: idD, Decision: store.DecisionReject, NeedsChanges: true, Comment: "",
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("已审终态应 409 优先,得 %d", resp.StatusCode)
	}
	drain(t, resp)
}

// ---- C:多轮关联(previous_id / round / next_id)----

type previousOut struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Decision      string `json:"decision"`
	ChosenVariant int    `json:"chosen_variant"`
	ChosenLabel   string `json:"chosen_label"`
	NeedsChanges  bool   `json:"needs_changes"`
	Comment       string `json:"comment"`
}

type detailChainOut struct {
	detailOut
	Previous *previousOut `json:"previous"`
	Round    int          `json:"round"`
	NextID   string       `json:"next_id"`
}

// TestSubmitPreviousIDRules previous_id 格式合法且存在才收;不存在/非法同
// 一句 400;来源项目不同、上一轮仍待审都不拦。
func TestSubmitPreviousIDRules(t *testing.T) {
	ts, _, _ := newTestServer(t)

	id1 := mustSubmit(t, ts, htmlVariant("A", "a"))

	// 合法:挂上一轮,响应与详情都带 previous_id
	in := submitIn{Title: "第二轮", Variants: []variantIn{htmlVariant("A2", "a2")}, PreviousID: id1}
	resp := postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("带 previous_id 提交应 201,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	if d.PreviousID != id1 {
		t.Fatalf("响应应带 previous_id,得 %q", d.PreviousID)
	}

	// 不存在 → 400 固定文案
	in.PreviousID = "zzzzzz"
	resp = postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("previous_id 不存在应 400,得 %d", resp.StatusCode)
	}
	var e map[string]string
	decodeJSON(t, resp, &e)
	if want := "previous_id 对应的提交不存在"; e["error"] != want {
		t.Fatalf("错误文案 = %q,想 %q", e["error"], want)
	}

	// 格式非法 → 同一句 400(不区分两态,避免泄漏探测面)
	for _, bad := range []string{"BAD_ID", "abc12", "abc1234", "../etc"} {
		in.PreviousID = bad
		resp = postJSON(t, ts, "/api/submissions", in)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("非法 previous_id %q 应 400,得 %d", bad, resp.StatusCode)
		}
		decodeJSON(t, resp, &e)
		if want := "previous_id 对应的提交不存在"; e["error"] != want {
			t.Fatalf("非法 %q 文案 = %q,想 %q", bad, e["error"], want)
		}
	}

	// 跨项目允许 + 上一轮仍待审允许(不改上一轮状态)
	in.PreviousID = id1
	in.ProjectKey = "proj/other"
	in.ProjectName = "别的项目"
	resp = postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("跨项目挂上一轮应 201,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	drain(t, resp)
	var first detailOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+id1), &first)
	if first.Status != store.StatusPending {
		t.Fatalf("上一轮应保持待审,得 %q", first.Status)
	}
}

// mustSubmitPrev 提交并挂上一轮 id,返回新提交 id。
func mustSubmitPrev(t *testing.T, ts *httptest.Server, previousID string, variants ...variantIn) string {
	t.Helper()
	in := submitIn{Title: "测试提交", Variants: variants, PreviousID: previousID}
	resp := postJSON(t, ts, "/api/submissions", in)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("提交(带 previous)应 201,得 %d: %s", resp.StatusCode, drain(t, resp))
	}
	var d detailOut
	decodeJSON(t, resp, &d)
	return d.ID
}

// TestDetailRoundAndNext 三轮链:round 沿 previous_id 回数;next_id 取
// 最新后续;previous 只带一层。
func TestDetailRoundAndNext(t *testing.T) {
	ts, _, _ := newTestServer(t)

	id1 := mustSubmit(t, ts, htmlVariant("A", "a"), htmlVariant("B", "b"))
	two := 2
	if resp := postJSON(t, ts, "/api/review", reviewIn{
		ID: id1, Decision: store.DecisionChoose, Variant: &two,
		NeedsChanges: true, Comment: "手机端太挤",
	}); resp.StatusCode != http.StatusOK {
		t.Fatalf("第一轮裁决应 200,得 %d", resp.StatusCode)
	} else {
		drain(t, resp)
	}

	id2 := mustSubmitPrev(t, ts, id1, htmlVariant("A2", "a2"))
	id3 := mustSubmitPrev(t, ts, id2, htmlVariant("A3", "a3"))

	// 第三轮:round=3,previous=第二轮(只一层),无后续
	var d3 detailChainOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+id3), &d3)
	if d3.Round != 3 {
		t.Fatalf("第三轮 round = %d,想 3", d3.Round)
	}
	if d3.Previous == nil || d3.Previous.ID != id2 {
		t.Fatalf("第三轮 previous 应为第二轮,得 %+v", d3.Previous)
	}
	if d3.Previous.NeedsChanges || d3.Previous.Decision != "" {
		// 第二轮尚待审:previous 简要里 decision 为空、needs_changes false
		t.Fatalf("待审 previous 形状错: %+v", d3.Previous)
	}
	if d3.NextID != "" {
		t.Fatalf("第三轮不应有后续,得 %q", d3.NextID)
	}

	// 第二轮:round=2,previous=第一轮(已审,带裁决与批注),next=第三轮
	var d2 detailChainOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+id2), &d2)
	if d2.Round != 2 || d2.Previous == nil || d2.Previous.ID != id1 {
		t.Fatalf("第二轮链错: round=%d previous=%+v", d2.Round, d2.Previous)
	}
	if d2.Previous.Decision != store.DecisionChoose || d2.Previous.ChosenVariant != 2 {
		t.Fatalf("第一轮 previous 裁决错: %+v", d2.Previous)
	}
	if d2.Previous.ChosenLabel != "B" {
		t.Fatalf("第一轮 previous 选中标签 = %q,想 B", d2.Previous.ChosenLabel)
	}
	if !d2.Previous.NeedsChanges || d2.Previous.Comment != "手机端太挤" {
		t.Fatalf("第一轮 previous 批注错: %+v", d2.Previous)
	}
	if d2.NextID != id3 {
		t.Fatalf("第二轮 next_id = %q,想 %q", d2.NextID, id3)
	}

	// 首轮:round=1,无 previous,next=直接后续(第二轮)
	var d1 detailChainOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+id1), &d1)
	if d1.Round != 1 || d1.Previous != nil || d1.NextID != id2 {
		t.Fatalf("首轮链错: round=%d previous=%v next=%q(想 %s)", d1.Round, d1.Previous, d1.NextID, id2)
	}

	// 分叉:两条直接后续都指向首轮,取最新创建的一条
	id4 := mustSubmitPrev(t, ts, id1, htmlVariant("A4", "a4"))
	decodeJSON(t, get(t, ts, "/api/submissions/"+id1), &d1)
	if d1.NextID != id4 {
		t.Fatalf("分叉后 next_id 应取最新,得 %q,想 %q", d1.NextID, id4)
	}
}

// TestDetailPreviousCleaned 上一轮记录已被清理:previous 为空、round 数到
// 断链为止,详情不报错。
func TestDetailPreviousCleaned(t *testing.T) {
	ts, s, _ := newTestServer(t)
	id1 := mustSubmit(t, ts, htmlVariant("A", "a"))
	id2 := mustSubmitPrev(t, ts, id1, htmlVariant("A2", "a2"))

	if err := s.store.DeleteRecord(id1); err != nil {
		t.Fatalf("DeleteRecord(id1): %v", err)
	}
	var d detailChainOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+id2), &d)
	if d.Previous != nil {
		t.Fatalf("上一轮被清理后 previous 应为空,得 %+v", d.Previous)
	}
	if d.Round != 1 {
		t.Fatalf("链断后 round 应数到断处(1),得 %d", d.Round)
	}
}

// TestDetailRoundCycleGuard 环链(脏数据直改库构造)最多追 50 层,
// round 停在有限值,请求不跑飞。
func TestDetailRoundCycleGuard(t *testing.T) {
	ts, s, dataDir := newTestServer(t)
	id1 := mustSubmit(t, ts, htmlVariant("A", "a"))
	id2 := mustSubmitPrev(t, ts, id1, htmlVariant("A2", "a2"))

	// 直改库把第一轮也指向第二轮,造出 A↔B 环
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "mockit.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if _, err := db.Exec(`UPDATE submissions SET previous_id = ? WHERE id = ?`, id2, id1); err != nil {
		t.Fatalf("造环: %v", err)
	}
	_ = db.Close()
	// store 有连接池缓存,重开一条直读详情 API 即可(handler 每请求现查)
	var d detailChainOut
	decodeJSON(t, get(t, ts, "/api/submissions/"+id1), &d)
	if d.Round != 51 { // 首轮 1 + 最多追 50 层
		t.Fatalf("环链 round = %d,想 51(截断)", d.Round)
	}
	_ = s
}
