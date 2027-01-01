package mcp

// 工具层测试:三工具对 fake httptest serve 的行为、b64 提交断言、
// 参数校验、lock 缺失/ping 不通两路错误文案(F1:任何工具输出不得含 URL)。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mockit/internal/lifecycle"
	"mockit/internal/netaddr"
)

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSubmitInlineHTMLPostsB64(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		// 真实形状:server 的 subToJSON 返回完整详情对象,候选在 variants 数组(无 variant_count 字段)
		_, _ = io.WriteString(w, `{"id":"ab12cd","title":"登录页","note":"备注文案","status":"pending","decision":"","chosen_variant":0,"comment":"","created_at":1760000000,"reviewed_at":0,"pinned":false,"files_deleted":false,"variants":[{"seq":1,"label":"方案A","kind":"html","entry":"index.html","cleaned":false}]}`)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	s.detectProject = func() (string, string) { return "proj/current", "当前项目" }
	port := backend.Listener.Addr().(*net.TCPAddr).Port
	html := "<h1>你好</h1>"
	text, isErr := s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title": "登录页",
		"note":  "备注文案",
		"variants": []map[string]any{
			{"label": "方案A", "html": html},
		},
	}))
	if isErr {
		t.Fatalf("提交不应失败: %s", text)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/submissions" {
		t.Fatalf("请求 = %s %s, want POST /api/submissions", gotMethod, gotPath)
	}
	if gotBody["title"] != "登录页" || gotBody["note"] != "备注文案" {
		t.Fatalf("payload title/note 不符: %v", gotBody)
	}
	if gotBody["project_key"] != "proj/current" || gotBody["project_name"] != "当前项目" {
		t.Fatalf("payload 来源项目不符: %v", gotBody)
	}
	variants, _ := gotBody["variants"].([]any)
	v0, _ := variants[0].(map[string]any)
	if v0["label"] != "方案A" || v0["kind"] != "html" {
		t.Fatalf("variant0 = %v", v0)
	}
	dec, err := base64.StdEncoding.DecodeString(v0["content_b64"].(string))
	if err != nil {
		t.Fatalf("content_b64 非法: %v", err)
	}
	if string(dec) != html {
		t.Fatalf("b64 解码 = %q, want %q", dec, html)
	}
	// submit 返回 id + 全部审核地址(本机 + 局域网),端口取实例锁实际端口;
	// 候选链接不再逐个列(审核页里就能进),候选只列标签。
	detail := fmt.Sprintf("http://phone.test:%d/s/ab12cd", port)
	local := fmt.Sprintf("http://127.0.0.1:%d/s/ab12cd", port)
	for _, want := range []string{
		"ab12cd", "pending", "候选数=1",
		"审核链接(任选一个能打开的):",
		"  本机: " + local, "    在运行 mockit 的这台电脑上打开",
		"  局域网: " + detail, "    手机或其他电脑,连同一个 Wi-Fi / 路由器",
		"请把以上审核链接全部原样给用户(每个地址单独一行,写明用途),由用户挑能打开的。",
		"候选:", "  [1] 方案A",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("成功文本缺 %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, detail+"/v1") {
		t.Fatalf("成功文本不应再逐个列候选链接:\n%s", text)
	}
	if !strings.Contains(text, "来源项目: 当前项目") {
		t.Fatalf("成功文本缺来源项目:\n%s", text)
	}
}

func TestSubmitPathVariantsKindMapping(t *testing.T) {
	var gotBody map[string]any
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		// 真实形状:3 候选在 variants 数组(无 variant_count 字段)
		_, _ = io.WriteString(w, `{"id":"zz99zz","title":"多候选","note":"","status":"pending","decision":"","chosen_variant":0,"comment":"","created_at":1760000000,"reviewed_at":0,"pinned":false,"files_deleted":false,"variants":[{"seq":1,"label":"A","kind":"html","entry":"index.html","cleaned":false},{"seq":2,"label":"B","kind":"html","entry":"index.html","cleaned":false},{"seq":3,"label":"C","kind":"zip","entry":"index.html","cleaned":false}]}`)
	}))
	defer backend.Close()

	dir := t.TempDir()
	htmlPath := filepath.Join(dir, "a.html")
	htmPath := filepath.Join(dir, "b.htm")
	zipPath := filepath.Join(dir, "c.zip")
	htmlBody, htmBody, zipBody := "<p>page-a</p>", "<i>page-b</i>", []byte("PK\x03\x04 fake-zip-bytes")
	for _, f := range []struct {
		path string
		data []byte
	}{{htmlPath, []byte(htmlBody)}, {htmPath, []byte(htmBody)}, {zipPath, zipBody}} {
		if err := os.WriteFile(f.path, f.data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s, _, _ := newTestSrv(t, backend.URL)
	text, isErr := s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title": "多候选",
		"variants": []map[string]any{
			{"label": "A", "path": htmlPath},
			{"label": "B", "path": htmPath},
			{"label": "C", "path": zipPath},
		},
	}))
	if isErr {
		t.Fatalf("提交不应失败: %s", text)
	}
	variants, _ := gotBody["variants"].([]any)
	if len(variants) != 3 {
		t.Fatalf("variant 数 = %d, want 3", len(variants))
	}
	wantKinds := []string{"html", "html", "zip"}
	wantData := []string{htmlBody, htmBody, string(zipBody)}
	for i, v := range variants {
		m, _ := v.(map[string]any)
		if m["kind"] != wantKinds[i] {
			t.Fatalf("variant%d kind = %v, want %s", i, m["kind"], wantKinds[i])
		}
		dec, err := base64.StdEncoding.DecodeString(m["content_b64"].(string))
		if err != nil || string(dec) != wantData[i] {
			t.Fatalf("variant%d b64 解码不符: err=%v", i, err)
		}
	}
	// 候选只列序号与标签;不再 3×N 条候选链接淹没对话
	for _, want := range []string{"候选:", "  [1] A", "  [2] B", "  [3] C"} {
		if !strings.Contains(text, want) {
			t.Fatalf("成功文本缺候选 %q:\n%s", want, text)
		}
	}
	if !strings.Contains(text, "候选数=3") {
		t.Fatalf("成功文本缺候选数:\n%s", text)
	}
	if strings.Contains(text, "/s/zz99zz/v1") {
		t.Fatalf("成功文本不应再逐个列候选链接:\n%s", text)
	}
}

func TestSubmitOversizeRejected(t *testing.T) {
	s, _, _ := newTestSrv(t, "") // 不应触达网络与 lock
	big := strings.Repeat("a", maxFileBytes+1)
	text, isErr := s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title":    "超大内联",
		"variants": []map[string]any{{"label": "A", "html": big}},
	}))
	if !isErr || !strings.Contains(text, "20MB") {
		t.Fatalf("内联超限应报 20MB: isErr=%v text=%s", isErr, text)
	}

	dir := t.TempDir()
	bigPath := filepath.Join(dir, "big.html")
	if err := os.WriteFile(bigPath, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	text, isErr = s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title":    "超大文件",
		"variants": []map[string]any{{"label": "A", "path": bigPath}},
	}))
	if !isErr || !strings.Contains(text, "20MB") {
		t.Fatalf("path 超限应报 20MB: isErr=%v text=%s", isErr, text)
	}
}

func TestSubmitParamValidation(t *testing.T) {
	s, _, _ := newTestSrv(t, "")
	dir := t.TempDir()
	txtPath := filepath.Join(dir, "d.txt")
	if err := os.WriteFile(txtPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"缺title", map[string]any{"variants": []map[string]any{{"label": "A", "html": "<b/>"}}}, "title"},
		{"缺variants", map[string]any{"title": "t"}, "候选"},
		{"html与path二选一", map[string]any{"title": "t", "variants": []map[string]any{{"label": "A", "html": "<b/>", "path": txtPath}}}, "二选一"},
		{"两者皆无", map[string]any{"title": "t", "variants": []map[string]any{{"label": "A"}}}, "之一"},
		{"坏扩展名", map[string]any{"title": "t", "variants": []map[string]any{{"label": "A", "path": txtPath}}}, "不支持的文件类型"},
	}
	for _, c := range cases {
		text, isErr := s.callTool(context.Background(), "mockit_submit", mustJSON(t, c.args))
		if !isErr {
			t.Fatalf("%s: 应报错, 得成功文本: %s", c.name, text)
		}
		if !strings.Contains(text, c.want) {
			t.Fatalf("%s: 文本缺 %q: %s", c.name, c.want, text)
		}
	}
}

func TestGetReviewAndListAgainstFakeServe(t *testing.T) {
	var gotQuery string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/submissions/ab12cd":
			_, _ = io.WriteString(w, `{"id":"ab12cd","title":"登录页","status":"pending","decision":"","chosen_variant":null,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/submissions":
			gotQuery = r.URL.RawQuery
			// 真实形状:server 列表契约是裸数组(api_test.go TestList 坐实),非 {items:[...]}
			_, _ = io.WriteString(w, `[{"id":"a1","title":"甲","note":"","status":"pending","decision":"","chosen_variant":0,"comment":"","created_at":1760000000,"reviewed_at":0,"pinned":false,"files_deleted":false,"variants":[{"seq":1,"label":"A","kind":"html","entry":"index.html","cleaned":false}]},{"id":"b2","title":"乙","note":"","status":"reviewed","decision":"approve","chosen_variant":0,"comment":"","created_at":1759990000,"reviewed_at":1760000000,"pinned":false,"files_deleted":false,"variants":[]}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	port := backend.Listener.Addr().(*net.TCPAddr).Port

	text, isErr := s.callTool(context.Background(), "mockit_get_review", mustJSON(t, map[string]any{"id": "ab12cd"}))
	if isErr {
		t.Fatalf("get_review 不应失败: %s", text)
	}
	for _, want := range []string{"ab12cd", "登录页", "pending(待审)", "未裁决"} {
		if !strings.Contains(text, want) {
			t.Fatalf("get_review 文本缺 %q:\n%s", want, text)
		}
	}
	for _, want := range []string{
		"审核链接(任选一个能打开的):",
		fmt.Sprintf("  本机: http://127.0.0.1:%d/s/ab12cd", port),
		fmt.Sprintf("  局域网: http://phone.test:%d/s/ab12cd", port),
		"请把以上审核链接全部原样给用户(每个地址单独一行,写明用途),由用户挑能打开的。",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("get_review 待审文本缺 %q:\n%s", want, text)
		}
	}

	text, isErr = s.callTool(context.Background(), "mockit_list", mustJSON(t, map[string]any{"status": "pending", "limit": 5}))
	if isErr {
		t.Fatalf("list 不应失败: %s", text)
	}
	if !strings.Contains(gotQuery, "status=pending") || !strings.Contains(gotQuery, "limit=5") {
		t.Fatalf("list 查询参数 = %q", gotQuery)
	}
	for _, want := range []string{"a1", "甲", "b2", "乙"} {
		if !strings.Contains(text, want) {
			t.Fatalf("list 文本缺 %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "http") {
		t.Fatalf("list 文本含 URL,违反 F6:\n%s", text)
	}
}

func TestGetReviewURLPolicy(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/submissions/ab12cd" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"ab12cd","title":"登录页","status":"reviewed","decision":"approve","chosen_variant":1,"comment":"可以","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/submissions/ef34gh" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"ef34gh","title":"空基址","status":"pending","decision":"","chosen_variant":null,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	text, isErr := s.callTool(context.Background(), "mockit_get_review", mustJSON(t, map[string]any{"id": "ab12cd"}))
	if isErr {
		t.Fatalf("已审 get_review 不应失败: %s", text)
	}
	for _, want := range []string{"reviewed(已审)", "approve", "可以"} {
		if !strings.Contains(text, want) {
			t.Fatalf("已审 get_review 文本缺 %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "http") {
		t.Fatalf("已审 get_review 不应附 URL:\n%s", text)
	}

	// lock.base_host 为空(旧探测歧义遗留)不影响新行为:
	// 地址由 MCP 实时枚举,不再依赖 lock 里的单一 base_host
	port := backend.Listener.Addr().(*net.TCPAddr).Port
	s.ensure = func() (*lifecycle.Lock, error) {
		return &lifecycle.Lock{Port: port, PID: os.Getpid(), Version: Version, Token: "t", BaseHost: ""}, nil
	}
	text, isErr = s.callTool(context.Background(), "mockit_get_review", mustJSON(t, map[string]any{"id": "ef34gh"}))
	if isErr {
		t.Fatalf("空 BaseHost 的 pending get_review 不应失败: %s", text)
	}
	for _, want := range []string{"ef34gh", "空基址", "pending(待审)", "未裁决", "A(html)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("空 BaseHost 的 pending get_review 文本缺 %q:\n%s", want, text)
		}
	}
	if want := fmt.Sprintf("  局域网: http://phone.test:%d/s/ef34gh", port); !strings.Contains(text, want) {
		t.Fatalf("空 BaseHost 也应按实时枚举附全部地址,缺 %q:\n%s", want, text)
	}
}

func TestListEmptyAndNoFilters(t *testing.T) {
	var gotQuery string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_, _ = io.WriteString(w, `[]`)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	s.detectProject = func() (string, string) { return "", "unknown" } // 空 key 模拟无法定位项目,应退回不过滤
	text, isErr := s.callTool(context.Background(), "mockit_list", json.RawMessage("{}"))
	if isErr {
		t.Fatalf("list 不应失败: %s", text)
	}
	if gotQuery != "" {
		t.Fatalf("无过滤参数时 query = %q, want 空", gotQuery)
	}
	if text != "暂无提交" {
		t.Fatalf("空列表文本 = %q, want 暂无提交", text)
	}
}

func TestListProjectScopeAndAll(t *testing.T) {
	var gotQuery string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_, _ = io.WriteString(w, `[{"id":"a1","title":"甲","project_key":"proj/current","project_name":"当前","status":"pending"},{"id":"b2","title":"乙","project_key":"proj/other","project_name":"其他","status":"pending"}]`)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	s.detectProject = func() (string, string) { return "proj/current", "当前" }
	text, isErr := s.callTool(context.Background(), "mockit_list", mustJSON(t, map[string]any{"status": "pending"}))
	if isErr {
		t.Fatalf("list 不应失败: %s", text)
	}
	if !strings.Contains(gotQuery, "project=proj") || !strings.Contains(gotQuery, "status=pending") {
		t.Fatalf("默认 list query = %q", gotQuery)
	}
	if strings.Contains(text, "项目:") {
		t.Fatalf("默认 list 不应追加项目显示:\n%s", text)
	}

	text, isErr = s.callTool(context.Background(), "mockit_list", mustJSON(t, map[string]any{"all": true}))
	if isErr {
		t.Fatalf("all list 不应失败: %s", text)
	}
	if gotQuery != "" {
		t.Fatalf("all=true query = %q, want 空", gotQuery)
	}
	for _, want := range []string{"〔项目: 当前〕", "〔项目: 其他〕"} {
		if !strings.Contains(text, want) {
			t.Fatalf("all list 缺 %q:\n%s", want, text)
		}
	}
}

func TestGetReviewProjectWarning(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/submissions/same12":
			_, _ = io.WriteString(w, `{"id":"same12","project_key":"proj/current","project_name":"当前","status":"pending","variants":[]}`)
		case "/api/submissions/other1":
			_, _ = io.WriteString(w, `{"id":"other1","project_key":"proj/other","project_name":"其他","status":"pending","variants":[]}`)
		case "/api/submissions/legacy":
			_, _ = io.WriteString(w, `{"id":"legacy","status":"pending","variants":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	s.detectProject = func() (string, string) { return "proj/current", "当前" }
	for _, tc := range []struct {
		id      string
		warn    bool
		project string
	}{
		{"same12", false, "当前"},
		{"other1", true, "其他"},
		{"legacy", false, "未知项目"},
	} {
		text, isErr := s.callTool(context.Background(), "mockit_get_review", mustJSON(t, map[string]any{"id": tc.id}))
		if isErr {
			t.Fatalf("%s get_review 不应失败: %s", tc.id, text)
		}
		if strings.HasPrefix(text, "⚠ 此提交来自项目") != tc.warn {
			t.Fatalf("%s 警告状态不符:\n%s", tc.id, text)
		}
		if !strings.Contains(text, "来源项目: "+tc.project) {
			t.Fatalf("%s 缺来源项目 %q:\n%s", tc.id, tc.project, text)
		}
	}
}

func TestUnknownTool(t *testing.T) {
	s, _, _ := newTestSrv(t, "")
	text, isErr := s.callTool(context.Background(), "mockit_nope", json.RawMessage("{}"))
	if !isErr || !strings.Contains(text, "未知工具") {
		t.Fatalf("未知工具应报错: isErr=%v text=%s", isErr, text)
	}
}

// ensure 失败(如拉起失败)应作为工具错误浮出,且不携带 URL。
func TestEnsureFailureSurfacesAsToolError(t *testing.T) {
	s, _, _ := newTestSrv(t, "")
	s.ensure = func() (*lifecycle.Lock, error) {
		return nil, errors.New("拉起 serve 失败: 启动 serve 进程失败: 权限不足")
	}
	text, isErr := s.callTool(context.Background(), "mockit_list", json.RawMessage("{}"))
	if !isErr {
		t.Fatalf("拉起失败应报错: %s", text)
	}
	if !strings.Contains(text, "拉起 serve 失败") {
		t.Fatalf("文案不符:\n%s", text)
	}
	if strings.Contains(text, "http") || strings.Contains(text, "://") {
		t.Fatalf("错误文案不得含 URL(F1 红线):\n%s", text)
	}
}

// F9(serve 活但 ping 不通)浮出为工具错误,提示人工处置且无 URL。
func TestF9SurfacesAsToolError(t *testing.T) {
	s, _, _ := newTestSrv(t, "")
	s.ensure = func() (*lifecycle.Lock, error) {
		return nil, errors.New(f9Hint)
	}
	text, isErr := s.callTool(context.Background(), "mockit_list", json.RawMessage("{}"))
	if !isErr {
		t.Fatalf("F9 应报错: %s", text)
	}
	if !strings.Contains(text, "ping 不通") || !strings.Contains(text, "人工处置") {
		t.Fatalf("文案应含 ping 不通与人工处置:\n%s", text)
	}
	if strings.Contains(text, "http") || strings.Contains(text, "://") {
		t.Fatalf("错误文案不得含 URL(F1 红线):\n%s", text)
	}
}

// 请求失败路径:lock 指向无人监听的死端口 → 定位成功(基址可拼)但请求被拒,
// 三工具的错误文案不得携带 Go http 客户端错误原文(形如
// Get "http://127.0.0.1:port/api/submissions": dial tcp ...,F1 红线)。
func TestRequestFailureTextHasNoURL(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	s, _, _ := newTestSrv(t, fmt.Sprintf("http://127.0.0.1:%d", deadPort))

	cases := []struct {
		name     string
		tool     string
		args     json.RawMessage
		wantHead string
	}{
		{"submit", "mockit_submit", mustJSON(t, map[string]any{
			"title":    "t",
			"variants": []map[string]any{{"label": "A", "html": "<b/>"}},
		}), "提交失败"},
		{"get_review", "mockit_get_review", mustJSON(t, map[string]any{"id": "ab12cd"}), "查询失败"},
		{"list", "mockit_list", json.RawMessage("{}"), "查询失败"},
	}
	for _, c := range cases {
		text, isErr := s.callTool(context.Background(), c.tool, c.args)
		if !isErr {
			t.Fatalf("%s: serve 拒连应报错, 得成功文本: %s", c.name, text)
		}
		if !strings.Contains(text, c.wantHead) {
			t.Fatalf("%s: 错误文案缺 %q:\n%s", c.name, c.wantHead, text)
		}
		if strings.Contains(text, "http") || strings.Contains(text, "://") {
			t.Fatalf("%s: 错误文案泄漏 URL(F1 红线):\n%s", c.name, text)
		}
	}
}

// 全真路径:ensure 返回活实例 lock → 工具正常拿数据。
func TestResolveViaEnsureHappyPath(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[]`)
	}))
	defer backend.Close()
	port := backend.Listener.Addr().(*net.TCPAddr).Port

	s, _, _ := newTestSrv(t, "")
	s.ensure = func() (*lifecycle.Lock, error) {
		return &lifecycle.Lock{Port: port, PID: os.Getpid(), Version: Version, Token: "t"}, nil
	}
	text, isErr := s.callTool(context.Background(), "mockit_list", json.RawMessage("{}"))
	if isErr {
		t.Fatalf("ensure 定位成功不应失败: %s", text)
	}
	if text != "暂无提交" {
		t.Fatalf("文本 = %q, want 暂无提交", text)
	}
}

// F8:IPv6 地址按 http://[address]:port 序列化(RFC 3986)。
func TestSubmitIPv6AddressBracketed(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"ab12cd","title":"t","status":"pending","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
	}))
	defer backend.Close()
	port := backend.Listener.Addr().(*net.TCPAddr).Port

	s, _, _ := newTestSrv(t, backend.URL)
	s.listAddresses = func(string, string) []netaddr.Address {
		return []netaddr.Address{{Kind: netaddr.KindLAN, Host: "fd00::1"}}
	}
	text, isErr := s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title":    "t",
		"variants": []map[string]any{{"label": "A", "html": "<b/>"}},
	}))
	if isErr {
		t.Fatalf("提交不应失败: %s", text)
	}
	if want := fmt.Sprintf("  局域网: http://[fd00::1]:%d/s/ab12cd", port); !strings.Contains(text, want) {
		t.Fatalf("IPv6 URL 应带方括号, 缺 %q:\n%s", want, text)
	}
}

// 旧“无法确定手机可达地址”分支已删除:枚举不到对外地址时仍有本机地址,
// submit 照常成功并要求用户自行挑能打开的(至少本机一定能审)。
func TestSubmitWithoutRemoteAddressStillSucceeds(t *testing.T) {
	var posted int
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted++
		_, _ = io.WriteString(w, `{"id":"ab12cd","status":"pending","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
	}))
	defer backend.Close()
	port := backend.Listener.Addr().(*net.TCPAddr).Port

	s, _, _ := newTestSrv(t, backend.URL)
	// base_host 留空(旧探测歧义形态)不再影响新 MCP;地址由 MCP 实时枚举
	s.ensure = func() (*lifecycle.Lock, error) {
		return &lifecycle.Lock{Port: port, BaseHost: ""}, nil
	}
	// 枚举只剩本机(模拟无 VPN、无局域网的机器)
	s.listAddresses = func(string, string) []netaddr.Address {
		return []netaddr.Address{{Kind: netaddr.KindLocal, Host: "127.0.0.1"}}
	}
	text, isErr := s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title":    "无对外地址",
		"variants": []map[string]any{{"label": "A", "html": "<b/>"}},
	}))
	if isErr {
		t.Fatalf("只剩本机地址也应成功提交: %s", text)
	}
	if posted != 1 {
		t.Fatalf("应发出提交请求(本机可审), posted=%d", posted)
	}
	for _, want := range []string{
		"已提交:id=ab12cd",
		"审核链接(任选一个能打开的):",
		fmt.Sprintf("  本机: http://127.0.0.1:%d/s/ab12cd", port),
		"    在运行 mockit 的这台电脑上打开",
		"由用户挑能打开的",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("文本缺 %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "无法确定手机可达地址") {
		t.Fatalf("不应再出现旧的失败文案:\n%s", text)
	}
}

// 端口漂移:submit URL 端口恒取实例锁实际端口,漂移后新提交自动跟随(D16)。
func TestSubmitURLPortFollowsLock(t *testing.T) {
	b1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"aa11aa","status":"pending","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
	}))
	defer b1.Close()
	b2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"bb22bb","status":"pending","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
	}))
	defer b2.Close()
	p1 := b1.Listener.Addr().(*net.TCPAddr).Port
	p2 := b2.Listener.Addr().(*net.TCPAddr).Port

	s, _, _ := newTestSrv(t, b1.URL) // ensure 初始指向 p1
	cur := p1
	s.ensure = func() (*lifecycle.Lock, error) {
		return &lifecycle.Lock{Port: cur, BaseHost: "phone.test"}, nil
	}

	text, isErr := s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title": "漂移前", "variants": []map[string]any{{"label": "A", "html": "<b/>"}},
	}))
	if isErr || !strings.Contains(text, fmt.Sprintf("http://phone.test:%d/s/aa11aa", p1)) {
		t.Fatalf("漂移前 URL 端口应取 lock 实际端口 %d: isErr=%v\n%s", p1, isErr, text)
	}

	cur = p2 // 模拟漂移:实例锁换端口,ensure 复查读到新 lock
	text, isErr = s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title": "漂移后", "variants": []map[string]any{{"label": "A", "html": "<b/>"}},
	}))
	if isErr || !strings.Contains(text, fmt.Sprintf("http://phone.test:%d/s/bb22bb", p2)) {
		t.Fatalf("漂移后 URL 端口应跟随新 lock 端口 %d: isErr=%v\n%s", p2, isErr, text)
	}
	if strings.Contains(text, fmt.Sprintf(":%d/", p1)) {
		t.Fatalf("漂移后不得再出现旧端口:\n%s", text)
	}
}

// ADR 0001/票 13:ensure 定位到比自己新的 serve 时,下一个工具结果末尾应
// 附一次"MCP 旧于 serve,请重启 Claude Code"提示;同一进程后续结果不再附。
// 走完整 tools/call 往返(提示在应答点追加,取消的调用不消耗提示)。
func TestNewerServeHintAppendedOnce(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[]`)
	}))
	defer backend.Close()
	s, out, _ := newTestSrv(t, backend.URL)
	port := backend.Listener.Addr().(*net.TCPAddr).Port
	newer := "9.9.9"
	s.ensure = func() (*lifecycle.Lock, error) {
		return &lifecycle.Lock{Port: port, PID: os.Getpid(), Version: newer, Token: "t", BaseHost: "phone.test"}, nil
	}
	callLine := func(id int) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"mockit_list","arguments":{}}}`+"\n", id)
	}
	// 两次调用串行跑(各自走完整 loop 往返):并发时提示会落到任意一个
	// 先应答的结果上,与"下一个工具结果"的验收口径不一致。
	toolCallText := func(id int) string {
		t.Helper()
		if code := s.loop(strings.NewReader(callLine(id))); code != 0 {
			t.Fatalf("loop 退出码 = %d, want 0", code)
		}
		envs := outLines(t, out)
		if len(envs) == 0 {
			t.Fatal("无响应")
		}
		res := wantNoErrorResp(t, envs[len(envs)-1]) // 本次 loop 新增的响应
		content, _ := res["content"].([]any)
		if len(content) != 1 {
			t.Fatalf("结果 content 数 = %d, want 1", len(content))
		}
		c, _ := content[0].(map[string]any)
		text, _ := c["text"].(string)
		return text
	}

	first := toolCallText(1)
	for _, want := range []string{"旧于 serve", newer, "请完全退出并重启 Claude Code"} {
		if !strings.Contains(first, want) {
			t.Fatalf("首个工具结果应附重启提示(缺 %q):\n%s", want, first)
		}
	}
	second := toolCallText(2)
	if strings.Contains(second, "请完全退出并重启") {
		t.Fatalf("提示每进程只应附一次,第二个结果不得再附:\n%s", second)
	}
}

// ---- A/C:previous_id 透传与「下一步」输出 ----

// TestSubmitPreviousIDPassThrough submit 的 previous_id 原样进 payload
// (首轮不传则不带空串污染)。
func TestSubmitPreviousIDPassThrough(t *testing.T) {
	var gotBody map[string]any
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ab12cd","status":"pending","variants":[{"seq":1,"label":"A","kind":"html"}]}`)
	}))
	defer backend.Close()

	s, _, _ := newTestSrv(t, backend.URL)
	text, isErr := s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title":       "第二轮",
		"previous_id": "prv001",
		"variants":    []map[string]any{{"label": "A", "html": "<p>x</p>"}},
	}))
	if isErr {
		t.Fatalf("提交不应失败: %s", text)
	}
	if gotBody["previous_id"] != "prv001" {
		t.Fatalf("payload previous_id = %v,想 prv001", gotBody["previous_id"])
	}

	// 不带 previous_id:payload 里也带空串(serve 侧按空=首轮处理)
	_, isErr = s.callTool(context.Background(), "mockit_submit", mustJSON(t, map[string]any{
		"title":    "首轮",
		"variants": []map[string]any{{"label": "A", "html": "<p>x</p>"}},
	}))
	if isErr {
		t.Fatal("首轮提交不应失败")
	}
	if v, ok := gotBody["previous_id"].(string); !ok || v != "" {
		t.Fatalf("首轮 payload previous_id 应为空串,得 %v", gotBody["previous_id"])
	}
}

// TestGetReviewNextSteps 每种已审裁决后跟一行「下一步」,让 agent 不可能
// 误解动作;待审不加。
func TestGetReviewNextSteps(t *testing.T) {
	serve := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}))
	}

	type tc struct {
		name string
		body string
		want []string
		bad  []string
	}
	tcs := []tc{
		{
			name: "approve 无批注",
			body: `{"id":"ap0001","title":"t","status":"reviewed","decision":"approve","chosen_variant":null,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`,
			want: []string{"下一步: 按候选 1 实现"},
			bad:  []string{"改完", "重新提交"},
		},
		{
			name: "choose 带批注",
			body: `{"id":"ch0002","title":"t","status":"reviewed","decision":"choose","chosen_variant":2,"comment":"顺手加个图标","variants":[{"seq":1,"label":"A","kind":"html"},{"seq":2,"label":"B","kind":"html"}]}`,
			want: []string{"下一步: 按候选 2 实现;批注里的补充一并处理"},
		},
		{
			name: "needs_changes",
			body: `{"id":"nc0003","title":"t","status":"reviewed","decision":"choose","chosen_variant":2,"needs_changes":true,"comment":"手机端按钮太挤","variants":[{"seq":1,"label":"A","kind":"html"},{"seq":2,"label":"B","kind":"html"}]}`,
			want: []string{
				"裁决: 改后再审(方向定为候选 2·B)",
				"下一步: 以候选 2 为基础按批注修改,改完用 mockit_submit 重新提交(previous_id 填 nc0003),先不要开始正式实现",
			},
			bad: []string{"按候选 2 实现"},
		},
		{
			name: "approve + needs_changes",
			body: `{"id":"nc0004","title":"t","status":"reviewed","decision":"approve","needs_changes":true,"comment":"改文案","variants":[{"seq":1,"label":"唯一","kind":"html"}]}`,
			want: []string{
				"裁决: 改后再审(方向定为候选 1·唯一)",
				"下一步: 以候选 1 为基础按批注修改,改完用 mockit_submit 重新提交(previous_id 填 nc0004),先不要开始正式实现",
			},
		},
		{
			name: "reject",
			body: `{"id":"rj0005","title":"t","status":"reviewed","decision":"reject","comment":"方向不对","variants":[{"seq":1,"label":"A","kind":"html"}]}`,
			want: []string{"下一步: 按批注重做候选,重新提交(previous_id 填 rj0005)"},
			bad:  []string{"按候选 1 实现"},
		},
		{
			name: "待审不加",
			body: `{"id":"pd0006","title":"t","status":"pending","decision":"","chosen_variant":null,"comment":"","variants":[{"seq":1,"label":"A","kind":"html"}]}`,
			want: []string{"pending(待审)"},
			bad:  []string{"下一步"},
		},
	}

	for _, c := range tcs {
		t.Run(c.name, func(t *testing.T) {
			backend := serve(c.body)
			defer backend.Close()
			s, _, _ := newTestSrv(t, backend.URL)
			text, isErr := s.callTool(context.Background(), "mockit_get_review", mustJSON(t, map[string]any{"id": "whatever"}))
			if isErr {
				t.Fatalf("get_review 不应失败: %s", text)
			}
			for _, want := range c.want {
				if !strings.Contains(text, want) {
					t.Fatalf("文本缺 %q:\n%s", want, text)
				}
			}
			for _, bad := range c.bad {
				if strings.Contains(text, bad) {
					t.Fatalf("文本不应含 %q:\n%s", bad, text)
				}
			}
		})
	}
}

// TestSubmitSchemaHasPreviousID 工具 schema 暴露 previous_id,agent 才能发现参数。
func TestSubmitSchemaHasPreviousID(t *testing.T) {
	var defs toolsListResult
	b, err := json.Marshal(toolsListResult{Tools: toolDefs()})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &defs); err != nil {
		t.Fatal(err)
	}
	var submit *toolDef
	for i, d := range defs.Tools {
		if d.Name == "mockit_submit" {
			submit = &defs.Tools[i]
			break
		}
	}
	if submit == nil {
		t.Fatal("工具清单缺 mockit_submit")
	}
	props, _ := submit.InputSchema["properties"].(map[string]any)
	if _, ok := props["previous_id"]; !ok {
		t.Fatalf("mockit_submit schema 缺 previous_id: %v", props)
	}
}
