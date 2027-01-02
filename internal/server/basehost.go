package server

// server.lock 的 base_host 选取(兼容旧版 MCP:它们只会拼单条链接)。
//
// 新版工具输出与页面已改为实时列出全部候选地址(internal/netaddr),
// 不再依赖落盘的 base_host;但 0.4.0 的旧 MCP 仍靠它拼审核链接,故 serve
// 启动时仍写入一个“最可能被别的设备打开”的 host:
// external_url > 第一个虚拟局域网地址 > 第一个局域网地址 > 127.0.0.1。
// 探测与枚举共用 internal/netaddr,不在此重复实现网卡探测。

import (
	"mockit/internal/netaddr"
)

// listAddresses 枚举候选地址;包级变量供测试注入,单测不依赖真实网卡。
var listAddresses = netaddr.List

// pickBaseHost 从候选地址里选 base_host:configured 优先,其次 vpn、lan,
// 都没有则回退 127.0.0.1(总比空值好——旧 MCP 拿到空值会直接报错)。
func pickBaseHost(externalURL, listenAddr string) string {
	var lan, vpn string
	for _, a := range listAddresses(externalURL, listenAddr) {
		switch a.Kind {
		case netaddr.KindConfigured:
			return a.Host
		case netaddr.KindVPN:
			if vpn == "" {
				vpn = a.Host
			}
		case netaddr.KindLAN:
			if lan == "" {
				lan = a.Host
			}
		}
	}
	if vpn != "" {
		return vpn
	}
	if lan != "" {
		return lan
	}
	return "127.0.0.1"
}
