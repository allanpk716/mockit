// Package netaddr 实时枚举“能打开 mockit 的候选地址”,并给每类地址
// 配上用户能看懂的用途说明。
//
// 设计动机:旧探测只认 NetBird 的 100.64.0.0/10 唯一命中,没装虚拟局域网的
// 机器拼不出任何链接,装了的机器点自己的虚拟网地址又会超时。这里改为
// 一次列出本机/局域网/虚拟局域网(以及配置的固定地址),由用户挑能打开的;
// 枚举是实时的,换 Wi-Fi 后地址跟着变,不落盘、不过期。
package netaddr

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// Kind 是一类候选地址的用途分类。
type Kind string

const (
	// KindConfigured 是配置文件里指定的 external_url(裸域名或 IP)。
	KindConfigured Kind = "configured"
	// KindLocal 是本机回环地址,运行 mockit 的电脑自己一定能打开。
	KindLocal Kind = "local"
	// KindLAN 是局域网地址,同一 Wi-Fi / 路由器下的手机、电脑可用。
	KindLAN Kind = "lan"
	// KindVPN 是虚拟局域网地址,跨网络时经 NetBird / Tailscale 等可用。
	KindVPN Kind = "vpn"
)

// Label 是给用户看的分类名。
func (k Kind) Label() string {
	switch k {
	case KindConfigured:
		return "固定地址"
	case KindLocal:
		return "本机"
	case KindLAN:
		return "局域网"
	case KindVPN:
		return "虚拟局域网"
	default:
		return string(k)
	}
}

// Hint 解释这类地址给谁用、怎么用;工具输出与页面共用同一份文案。
func (k Kind) Hint() string {
	switch k {
	case KindConfigured:
		return "配置文件里指定的 external_url"
	case KindLocal:
		return "在运行 mockit 的这台电脑上打开"
	case KindLAN:
		return "手机或其他电脑,连同一个 Wi-Fi / 路由器"
	case KindVPN:
		return "不在同一网络时用,设备要登录同一个虚拟局域网(NetBird / Tailscale 等)"
	default:
		return ""
	}
}

// Address 是一个候选可达地址。Interface 记录来源网卡名,便于排查
// (“这个 100.x 是哪块卡”),configured / local 无网卡可记,留空。
type Address struct {
	Kind      Kind
	Host      string
	Interface string
}

// localHost 是本机地址固定取 127.0.0.1(IPv6 回环在部分旧系统不可达,
// 也不便口头告知用户)。
const localHost = "127.0.0.1"

// URL 拼出 http:// + 地址 + 端口 + path。IPv6 经 net.JoinHostPort 自动
// 加方括号(RFC 3986);path 为空返回基址,不带前导斜杠时补一个。
func URL(a Address, port int, path string) string {
	u := "http://" + net.JoinHostPort(a.Host, strconv.Itoa(port))
	if path == "" {
		return u
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return u + path
}

// Interface 是枚举到的网卡:名字、系统标志(判 up / loopback)与带掩码的
// 地址。默认实现来自 net.Interfaces,测试直接注入本结构。
type Interface struct {
	Name  string
	Flags net.Flags
	Addrs []*net.IPNet
}

// EnumInterfaces 枚举本机网卡及其地址。包级变量供测试注入——单测不得
// 依赖真实网卡;调用方应把枚举失败当“没有更多地址”处理,不因此报错。
var EnumInterfaces = func() ([]Interface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]Interface, 0, len(ifaces))
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue // 单块网卡枚举失败不拖垮整体
		}
		info := Interface{Name: ifc.Name, Flags: ifc.Flags}
		for _, a := range addrs {
			switch v := a.(type) {
			case *net.IPNet:
				info.Addrs = append(info.Addrs, v)
			case *net.IPAddr:
				info.Addrs = append(info.Addrs, &net.IPNet{IP: v.IP})
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// DefaultRouteIP 探测默认出口的本地 IPv4:向 TEST-NET 的 192.0.2.1:9 建一次
// UDP“连接”(不发包),取内核选路结果里的本地地址;失败返回错误,调用方
// 按枚举顺序排序。包级变量供测试注入。
var DefaultRouteIP = func() (net.IP, error) {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return nil, err
	}
	defer c.Close()
	ua, ok := c.LocalAddr().(*net.UDPAddr)
	if !ok || ua.IP == nil {
		return nil, fmt.Errorf("默认出口本地地址不是 UDP 地址")
	}
	return ua.IP, nil
}

// 监听地址的三种可达范围。
const (
	listenAll      = iota // 空串/0.0.0.0/:::全部地址都可能被监听到
	listenLoopback        // 只监听回环:只有本机能打开
	listenSpecific        // 只监听具体某 IP:只有该地址可打开
)

// List 实时枚举候选地址,顺序固定:configured → local → lan → vpn;
// 同一 host 去重留靠前的。listenAddr 约束实际可达范围(全监听/回环/具体
// IP),external_url 非空时以配置的固定地址优先。
// 正常情况至少返回 local 一条;仅当监听具体 IP 时不含 127.0.0.1。
func List(externalURL, listenAddr string) []Address {
	var out []Address
	if host := strings.TrimSpace(externalURL); host != "" {
		out = append(out, Address{Kind: KindConfigured, Host: host})
	}
	mode, host := listenMode(listenAddr)
	switch mode {
	case listenAll:
		out = append(out, Address{Kind: KindLocal, Host: localHost})
		out = append(out, enumerated()...)
	case listenLoopback:
		out = append(out, Address{Kind: KindLocal, Host: localHost})
	case listenSpecific:
		out = append(out, Address{Kind: specificKind(host), Host: host, Interface: owningInterface(host)})
	}
	return dedupe(out)
}

// listenMode 判定监听地址的可达范围,并给出具体 IP 形态(已去方括号)。
// 识别不了的形态按全监听处理——那样的配置本就绑不上端口,由 serve 报错。
func listenMode(listenAddr string) (int, string) {
	a := strings.TrimSpace(listenAddr)
	switch a {
	case "", "0.0.0.0", "::":
		return listenAll, ""
	}
	host := a
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() {
			return listenLoopback, ""
		}
		return listenSpecific, host
	}
	return listenAll, ""
}

// specificKind 给“只监听某个具体 IP”分类:回环已在上游按 local 处理;
// CGNAT 段或落在隧道网卡上算 vpn,其余算 lan。公网监听地址也按 lan 列出:
// 这是用户显式配置的监听地址,不是我们主动探测通告。
func specificKind(host string) Kind {
	ip := net.ParseIP(host)
	if ip == nil {
		return KindLAN
	}
	if isCGNAT(ip) {
		return KindVPN
	}
	if ifc := owningInterface(host); ifc != "" && isTunnelName(ifc) {
		return KindVPN
	}
	return KindLAN
}

// enumerated 枚举网卡地址并按 lan / vpn 分类。排序:
//   - lan 里默认出口网卡排最前,且同一子网只留一个(优先默认出口的那个);
//   - vpn 保持枚举顺序。
func enumerated() []Address {
	ifaces, err := EnumInterfaces()
	if err != nil {
		return nil
	}
	defaultIP, derr := DefaultRouteIP()
	defaultIface := ""
	if derr == nil {
		defaultIface = interfaceOfAddress(ifaces, defaultIP)
	}

	type lanCand struct {
		addr   Address
		subnet string
		score  int // 2=默认出口本地地址;1=默认出口网卡;0=其余
	}
	var lans []lanCand
	var vpns []Address
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isBridgeName(ifc.Name) {
			continue // docker/WSL 等虚拟网桥的地址对用户设备不可达,不列出
		}
		tunnel := isTunnelName(ifc.Name)
		for _, n := range ifc.Addrs {
			if n == nil || n.IP == nil {
				continue
			}
			ip4 := n.IP.To4()
			if ip4 == nil {
				continue // 分类只认 IPv4,避免设备兼容性问题
			}
			if ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
				continue // 跳过回环与 169.254/16 链路本地地址
			}
			host := ip4.String()
			if isCGNAT(ip4) || tunnel {
				vpns = append(vpns, Address{Kind: KindVPN, Host: host, Interface: ifc.Name})
				continue
			}
			if !ip4.IsPrivate() {
				continue // 公网地址不主动通告
			}
			c := lanCand{
				addr:   Address{Kind: KindLAN, Host: host, Interface: ifc.Name},
				subnet: subnetKey(n),
				score:  0,
			}
			if derr == nil && defaultIP != nil && ip4.Equal(defaultIP) {
				c.score = 2
			} else if ifc.Name == defaultIface {
				c.score = 1
			}
			lans = append(lans, c)
		}
	}
	// 稳定排序:默认出口在前(分数高在前),再按子网去重,
	// 即“同一子网多个地址只留一个,优先默认出口的”。
	sort.SliceStable(lans, func(i, j int) bool { return lans[i].score > lans[j].score })
	out := make([]Address, 0, len(lans)+len(vpns))
	seenSubnet := make(map[string]struct{}, len(lans))
	for _, c := range lans {
		if _, ok := seenSubnet[c.subnet]; ok {
			continue
		}
		seenSubnet[c.subnet] = struct{}{}
		out = append(out, c.addr)
	}
	out = append(out, vpns...)
	return out
}

// subnetKey 取地址所在子网(掩码后的网络 + 前缀长度)作去重键;
// 无掩码(注入的纯地址)按 /32 处理,各自成组。
func subnetKey(n *net.IPNet) string {
	if n.Mask == nil {
		return n.IP.String() + "/32"
	}
	ones, bits := n.Mask.Size()
	if bits == 0 {
		return n.IP.String() + "/32"
	}
	return n.IP.Mask(n.Mask).String() + "/" + strconv.Itoa(ones)
}

// interfaceOfAddress 找到拥有指定地址的网卡名。
func interfaceOfAddress(ifaces []Interface, ip net.IP) string {
	for _, ifc := range ifaces {
		for _, n := range ifc.Addrs {
			if n != nil && n.IP != nil && n.IP.Equal(ip) {
				return ifc.Name
			}
		}
	}
	return ""
}

// owningInterface 枚举网卡找指定 host 的归属网卡(测试注入同样生效)。
func owningInterface(host string) string {
	ip := net.ParseIP(host)
	if ip == nil {
		return ""
	}
	ifaces, err := EnumInterfaces()
	if err != nil {
		return ""
	}
	return interfaceOfAddress(ifaces, ip)
}

// dedupe 按.host 去重,保留靠前的(顺序优先级即用途优先级)。
func dedupe(in []Address) []Address {
	out := make([]Address, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, a := range in {
		if _, ok := seen[a.Host]; ok {
			continue
		}
		seen[a.Host] = struct{}{}
		out = append(out, a)
	}
	return out
}

// cgnatNet 是 100.64.0.0/10(CGNAT 共享段,NetBird 默认落此)。
var cgnatNet = &net.IPNet{
	IP:   net.IPv4(100, 64, 0, 0),
	Mask: net.CIDRMask(10, 32),
}

func isCGNAT(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && cgnatNet.Contains(ip4)
}

// tunnelPrefixes / tunnelKeywords:隧道类网卡名(不分大小写)。前者按前缀
// 匹配(macOS utun、Linux tun/wg 等),后者按包含匹配 Windows 的长名字。
var (
	tunnelPrefixes = []string{"utun", "tun", "tap", "wg", "wt", "tailscale", "zt", "nb-", "netbird"}
	tunnelKeywords = []string{"wireguard", "tailscale", "zerotier", "netbird", "openvpn"}
)

func isTunnelName(name string) bool {
	n := strings.ToLower(name)
	for _, p := range tunnelPrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	for _, k := range tunnelKeywords {
		if strings.Contains(n, k) {
			return true
		}
	}
	return false
}

// bridgePrefixes / bridgeKeywords:虚拟网桥(容器/虚拟机),地址对用户设备
// 不可达,整体忽略。bridge1xx 是 macOS 虚拟机网桥,bridge0 是物理网桥不忽略;
// vEthernet 是 WSL / Hyper-V 的交换机名(小写后同样命中 veth 前缀,列出以示意图)。
var (
	bridgePrefixes = []string{"docker", "br-", "veth", "vethernet", "virbr", "vmnet", "vboxnet", "cni", "flannel", "podman"}
	bridgeKeywords = []string{"virtualbox", "vmware"}
)

func isBridgeName(name string) bool {
	n := strings.ToLower(name)
	for _, p := range bridgePrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	for _, k := range bridgeKeywords {
		if strings.Contains(n, k) {
			return true
		}
	}
	if rest, ok := strings.CutPrefix(n, "bridge"); ok && isBridge1xx(rest) {
		return true
	}
	return false
}

// isBridge1xx 报告 s 是否恰为 1xx 三位数字(bridge100~bridge199)。
func isBridge1xx(s string) bool {
	if len(s) != 3 || s[0] != '1' {
		return false
	}
	for i := 1; i < 3; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
