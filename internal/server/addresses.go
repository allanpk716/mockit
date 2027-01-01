package server

// 「换设备打开」后端:/api/addresses 实时枚举候选地址、/api/qr 只对
// 候选地址生成二维码、/assets/share.js 供列表与详情两页共用前端逻辑。
//
// 地址不落盘、不缓存:换 Wi-Fi、插拔虚拟局域网后下一次请求就是新结果,
// 修掉了“server.lock 里的 base_host 随网络变化过期”的问题。

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"rsc.io/qr"

	"mockit/internal/netaddr"
)

// addressSettings 承载地址枚举所需的运行时信息。set 在 HTTP 启动前完成,
// 之后只读;list 与 netaddr.List 同签名,测试注入假枚举。
type addressSettings struct {
	externalURL string
	listenAddr  string
	port        int
	list        func(externalURL, listenAddr string) []netaddr.Address
}

func newAddressSettings() *addressSettings {
	return &addressSettings{list: netaddr.List}
}

func (a *addressSettings) set(externalURL, listenAddr string, port int) {
	a.externalURL = externalURL
	a.listenAddr = listenAddr
	a.port = port
}

// addressJSON 是 /api/addresses 的响应条目。base_url 已含实际监听端口
// (含端口漂移),前端直接展示/复制,不必再拼。
type addressJSON struct {
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	Hint    string `json:"hint"`
	Host    string `json:"host"`
	BaseURL string `json:"base_url"`
}

// handleAddresses 实时枚举候选地址。失败不在本端点表达:枚举失败时
// netaddr 仍返回 local,页面照常能给出“本机可用”。
func (s *Server) handleAddresses(w http.ResponseWriter, r *http.Request) {
	addrs := s.addrs.list(s.addrs.externalURL, s.addrs.listenAddr)
	out := make([]addressJSON, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, addressJSON{
			Kind:    string(a.Kind),
			Label:   a.Kind.Label(),
			Hint:    a.Kind.Hint(),
			Host:    a.Host,
			BaseURL: netaddr.URL(a, s.addrs.port, ""),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// maxQRURL 限制二维码内容长度:审核链接远短于此,超长按拒绝处理。
const maxQRURL = 2048

// handleQR 生成二维码图片(SVG,白底黑码,四周 4 格静区)。
// 只接受 host:port 与 /api/addresses 当前某条一致的 URL——否则这个端点
// 会退化成任意内容的二维码服务,被拿去生成钓鱼链接。
func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	u := strings.TrimSpace(r.URL.Query().Get("u"))
	if u == "" || len(u) > maxQRURL {
		writeErr(w, http.StatusBadRequest, "u 不能为空且不超过 2048 字")
		return
	}
	if !s.addrs.allowedURL(u) {
		writeErr(w, http.StatusBadRequest, "只支持当前可用地址的二维码")
		return
	}
	svg, err := qrSVG(u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "二维码生成失败")
		return
	}
	// 地址是实时枚举的:不缓存,换网络后二维码立即反映新地址。
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(svg))
}

// allowedURL 校验 u 是否与当前某条候选地址的 host:port 一致。
// 仅接受 http/https 且不带 userinfo,防止把端点当任意内容二维码机。
func (a *addressSettings) allowedURL(u string) bool {
	pu, err := url.Parse(u)
	if err != nil || pu.User != nil {
		return false
	}
	if pu.Scheme != "http" && pu.Scheme != "https" {
		return false
	}
	host, port, err := net.SplitHostPort(pu.Host)
	if err != nil {
		return false // base_url 一律带端口;无端口的形态不认
	}
	if port != strconv.Itoa(a.port) {
		return false
	}
	for _, addr := range a.list(a.externalURL, a.listenAddr) {
		if sameHost(addr.Host, host) {
			return true
		}
	}
	return false
}

// sameHost 比较两个 host:字符串不区分大小写;IP 字面量按语义比较
// (IPv4 与等价 IPv6 写法视为同一地址)。
func sameHost(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	ia, ib := net.ParseIP(a), net.ParseIP(b)
	return ia != nil && ib != nil && ia.Equal(ib)
}

// qrModulePx 是二维码渲染的像素密度;静态内容(80KB 内)可控,
// 手机扫码按屏幕宽度缩放,无需更大。
const qrModulePx = 8

// qrQuiet 是四周静区宽度(模块数),QR 规范建议 ≥4。
const qrQuiet = 4

// qrSVG 用 rsc.io/qr 编码 u 并输出 SVG:白底黑码、四周留静区。
func qrSVG(u string) (string, error) {
	code, err := qr.Encode(u, qr.L)
	if err != nil {
		return "", err
	}
	modules := code.Size + 2*qrQuiet
	px := modules * qrModulePx
	var b strings.Builder
	b.Grow(4096)
	// viewBox 按模块数计,rect 用整数坐标 + crispEdges,缩放不糊。
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="`)
	b.WriteString(strconv.Itoa(px))
	b.WriteString(`" height="`)
	b.WriteString(strconv.Itoa(px))
	b.WriteString(`" viewBox="0 0 `)
	b.WriteString(strconv.Itoa(modules))
	b.WriteString(" ")
	b.WriteString(strconv.Itoa(modules))
	b.WriteString(`" shape-rendering="crispEdges" role="img" aria-label="二维码">`)
	b.WriteString(`<rect width="` + strconv.Itoa(modules) + `" height="` + strconv.Itoa(modules) + `" fill="#fff"/>`)
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Black(x, y) {
				b.WriteString(`<rect x="`)
				b.WriteString(strconv.Itoa(x + qrQuiet))
				b.WriteString(`" y="`)
				b.WriteString(strconv.Itoa(y + qrQuiet))
				b.WriteString(`" width="1" height="1" fill="#000"/>`)
			}
		}
	}
	b.WriteString(`</svg>`)
	return b.String(), nil
}

// handleShareJS 服务两页共用的「换设备打开」脚本。内容随二进制内嵌,
// 不做版本协商;no-store 保证升级后页面立刻拿到新脚本。
func (s *Server) handleShareJS(w http.ResponseWriter, r *http.Request) {
	b, err := webFiles.ReadFile("web/share.js")
	if err != nil {
		http.Error(w, "脚本缺失", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}
