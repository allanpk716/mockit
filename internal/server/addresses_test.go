package server

// 「换设备打开」后端测试:/api/addresses 实时枚举、/api/qr 只接受当前
// 候选地址、/assets/share.js 提供。地址枚举一律注入,不依赖真实网卡。

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"rsc.io/qr"

	"mockit/internal/netaddr"
	"mockit/internal/store"
)

// newAddressTestServer 构造带注入地址的 handler 层测试服务。
// 注意先配 addrs 再建 httptest 服务,避免与请求 goroutine 竞争。
func newAddressTestServer(t *testing.T, port int, list func(externalURL, listenAddr string) []netaddr.Address) *httptest.Server {
	t.Helper()
	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := newServer(dataDir, st, "test-token", log.New(io.Discard, "", 0))
	s.addrs.set("", "0.0.0.0", port)
	if list != nil {
		s.addrs.list = list
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func testAddrs() []netaddr.Address {
	return []netaddr.Address{
		{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
		{Kind: netaddr.KindLAN, Host: "192.168.1.20", Interface: "en0"},
		{Kind: netaddr.KindVPN, Host: "100.64.1.2", Interface: "utun8"},
	}
}

func TestHandleAddresses(t *testing.T) {
	port := 18321
	ts := newAddressTestServer(t, port, func(string, string) []netaddr.Address {
		return testAddrs()
	})

	resp := get(t, ts, "/api/addresses")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态 = %d, want 200", resp.StatusCode)
	}
	b := string(drain(t, resp))
	for _, want := range []string{
		`"kind":"local"`, `"label":"本机"`, `"hint":"在运行 mockit 的这台电脑上打开"`,
		`"kind":"lan"`, `"label":"局域网"`, `"hint":"手机或其他电脑,连同一个 Wi-Fi / 路由器"`,
		`"kind":"vpn"`, `"label":"虚拟局域网"`,
		`"host":"192.168.1.20"`, `"base_url":"http://192.168.1.20:18321"`,
		`"host":"127.0.0.1"`, `"base_url":"http://127.0.0.1:18321"`,
		`"host":"100.64.1.2"`, `"base_url":"http://100.64.1.2:18321"`,
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("响应缺 %q:\n%s", want, b)
		}
	}
}

func TestHandleQRAcceptsCurrentAddress(t *testing.T) {
	port := 18322
	ts := newAddressTestServer(t, port, func(string, string) []netaddr.Address {
		return testAddrs()
	})
	u := "http://192.168.1.20:18322/s/ab12cd"
	resp := get(t, ts, "/api/qr?u="+u)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态 = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
		t.Fatalf("Content-Type = %q, want image/svg+xml", ct)
	}
	b := string(drain(t, resp))
	for _, want := range []string{"<svg", `fill="#fff"`, `fill="#000"`, `shape-rendering="crispEdges"`} {
		if !strings.Contains(b, want) {
			t.Fatalf("SVG 缺 %q:\n%.200s", want, b)
		}
	}
	// 静区:viewBox 尺寸 = 码模块数 + 8(两侧各 4 格)
	code, err := qr.Encode(u, qr.L)
	if err != nil {
		t.Fatalf("构造期望 QR: %v", err)
	}
	wantSize := code.Size + 2*qrQuiet
	if !strings.Contains(b, `viewBox="0 0 `+strconv.Itoa(wantSize)+" "+strconv.Itoa(wantSize)+`"`) {
		t.Fatalf("二维码应带 4 格静区(viewBox 应为 %d):\n%.200s", wantSize, b)
	}
}

func TestHandleQRRejectsForeignURL(t *testing.T) {
	port := 18323
	ts := newAddressTestServer(t, port, func(string, string) []netaddr.Address {
		return testAddrs()
	})
	cases := []struct {
		name string
		u    string
	}{
		{"任意内容", "https://example.com/phishing"},
		{"host不符", "http://10.99.99.99:18323/s/ab12cd"},
		{"端口不符", "http://192.168.1.20:9/s/ab12cd"},
		{"无端口", "http://192.168.1.20/s/ab12cd"},
		{"非http", "ftp://192.168.1.20:18323/"},
		{"空参数", ""},
	}
	for _, c := range cases {
		resp := get(t, ts, "/api/qr?u="+c.u)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: 状态 = %d, want 400", c.name, resp.StatusCode)
		}
	}
}

func TestHandleShareJS(t *testing.T) {
	port := 18324
	ts := newAddressTestServer(t, port, func(string, string) []netaddr.Address {
		return testAddrs()
	})
	resp := get(t, ts, "/assets/share.js")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("状态 = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/javascript") {
		t.Fatalf("Content-Type = %q, want application/javascript", ct)
	}
	b := string(drain(t, resp))
	for _, want := range []string{
		"/api/addresses",
		"/api/qr?u=",
		"navigator.clipboard",
		"document.execCommand('copy')",
		"这台电脑没有连接局域网,其他设备暂时打不开",
		"mockit-share-entry",
		"data-share-path",
		"window.mockitShare",
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("share.js 缺关键标记 %q", want)
		}
	}
}
