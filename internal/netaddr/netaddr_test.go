package netaddr

// netaddr 表驱动测试:分类、排序、同子网去重、网桥过滤、listenAddr 约束
// 与 URL 拼接。一律注入网卡与默认出口,不依赖真实网络环境。

import (
	"errors"
	"net"
	"reflect"
	"testing"
)

// iface 便捷构造一块测试网卡;addrs 形如 "192.168.1.20/24"。
func iface(name string, addrs ...string) Interface {
	out := Interface{Name: name, Flags: net.FlagUp}
	for _, s := range addrs {
		ip, ipnet, err := net.ParseCIDR(s)
		if err != nil {
			// 不带掩码的纯地址(等同 *net.IPAddr 形态):按 /32 处理
			ip = net.ParseIP(s)
			if ip == nil {
				panic("bad test address " + s)
			}
			ipnet = &net.IPNet{IP: ip}
		}
		ipnet.IP = ip
		out.Addrs = append(out.Addrs, ipnet)
	}
	return out
}

// loiface 构造回环网卡(枚举时应整块跳过)。
func loiface(addrs ...string) Interface {
	i := iface("lo0", addrs...)
	i.Flags = net.FlagUp | net.FlagLoopback
	return i
}

// downiface 构造 down 状态网卡(应整块跳过)。
func downiface(name string, addrs ...string) Interface {
	i := iface(name, addrs...)
	i.Flags = 0
	return i
}

// inject 注入网卡枚举与默认出口并注册还原。
func inject(t *testing.T, ifaces []Interface, defaultRoute string) {
	t.Helper()
	oldEnum, oldRoute := EnumInterfaces, DefaultRouteIP
	EnumInterfaces = func() ([]Interface, error) { return ifaces, nil }
	DefaultRouteIP = func() (net.IP, error) {
		if defaultRoute == "" {
			return nil, errors.New("无默认路由")
		}
		return net.ParseIP(defaultRoute), nil
	}
	t.Cleanup(func() { EnumInterfaces, DefaultRouteIP = oldEnum, oldRoute })
}

// addrs 只比较 kind/host/interface 的便捷断言形态。
func addrs(as ...Address) []Address { return as }

func TestListNoVPN(t *testing.T) {
	inject(t, []Interface{loiface("127.0.0.1/8"), iface("en0", "192.168.1.20/24", "fe80::1/64")}, "")
	got := List("", "")
	want := addrs(
		Address{Kind: KindLocal, Host: "127.0.0.1"},
		Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}

func TestListNetBirdAndTailscale(t *testing.T) {
	inject(t, []Interface{
		iface("en0", "192.168.1.20/24"),
		iface("utun8", "100.100.1.5/32"),
		iface("tailscale0", "10.24.0.7/32"),
	}, "")
	got := List("", "")
	want := addrs(
		Address{Kind: KindLocal, Host: "127.0.0.1"},
		Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"},
		Address{Kind: KindVPN, Host: "100.100.1.5", Interface: "utun8"},
		// tailscale0 是隧道类接口:10.24.0.7 虽是私网段也按 vpn 归类
		Address{Kind: KindVPN, Host: "10.24.0.7", Interface: "tailscale0"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}

func TestListFiltersVirtualBridges(t *testing.T) {
	inject(t, []Interface{
		iface("en0", "192.168.1.20/24"),
		iface("docker0", "172.17.0.1/16"),
		iface("br-abc123", "172.18.0.1/16"),
		iface("veth2f91a12", "10.99.0.2/24"),
		iface("virbr0", "192.168.122.1/24"),
		iface("vmnet8", "172.16.87.1/24"),
		iface("vEthernet (WSL)", "172.30.16.1/20"),
		iface("vEthernet (Hyper-V)", "192.168.55.1/24"),
		iface("bridge100", "192.168.66.1/24"),
		iface("bridge0", "192.168.77.1/24"), // 物理网桥:不忽略
	}, "192.168.1.20")
	got := List("", "")
	want := addrs(
		Address{Kind: KindLocal, Host: "127.0.0.1"},
		Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"},
		Address{Kind: KindLAN, Host: "192.168.77.1", Interface: "bridge0"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}

// 同子网双网卡:192.168.100.137 与 192.168.100.100 同 /24,
// 默认出口是前者 → 只留前者;默认出口失败时按枚举顺序留第一个。
func TestListSameSubnetKeepsDefaultRoute(t *testing.T) {
	ifaces := []Interface{
		iface("en0", "192.168.100.137/24"),
		iface("en1", "192.168.100.100/24"),
	}
	inject(t, ifaces, "192.168.100.137")
	got := List("", "")
	want := addrs(
		Address{Kind: KindLocal, Host: "127.0.0.1"},
		Address{Kind: KindLAN, Host: "192.168.100.137", Interface: "en0"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("默认出口优先: List = %+v, want %+v", got, want)
	}

	// 出口探测失败(默认路由为空):按枚举顺序留第一个
	inject(t, ifaces, "")
	got = List("", "")
	want[1] = Address{Kind: KindLAN, Host: "192.168.100.137", Interface: "en0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("无默认路由: List = %+v, want %+v", got, want)
	}

	// 枚举顺序反过来且无默认路由:留在前的 .100
	inject(t, []Interface{iface("en1", "192.168.100.100/24"), iface("en0", "192.168.100.137/24")}, "")
	got = List("", "")
	want[1] = Address{Kind: KindLAN, Host: "192.168.100.100", Interface: "en1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("枚举顺序兜底: List = %+v, want %+v", got, want)
	}
}

// 不同子网双网卡:两个都保留,默认出口网卡的地址排第一。
func TestListDifferentSubnetsDefaultFirst(t *testing.T) {
	ifaces := []Interface{
		iface("en1", "10.0.0.5/8"),
		iface("en0", "192.168.1.10/24"),
	}
	// 默认出口在 en1:en1 的两个子网地址都排到 lan 首位
	inject(t, ifaces, "10.0.0.5")
	got := List("", "")
	want := addrs(
		Address{Kind: KindLocal, Host: "127.0.0.1"},
		Address{Kind: KindLAN, Host: "10.0.0.5", Interface: "en1"},
		Address{Kind: KindLAN, Host: "192.168.1.10", Interface: "en0"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}

// 默认出口落在隧道接口:不影响分类,只影响 lan 排序(此处 lan 保持枚举顺序)。
func TestListDefaultRouteOnTunnelOnlySorts(t *testing.T) {
	inject(t, []Interface{
		iface("en0", "192.168.1.10/24"),
		iface("utun9", "100.90.0.1/32"),
	}, "100.90.0.1")
	got := List("", "")
	want := addrs(
		Address{Kind: KindLocal, Host: "127.0.0.1"},
		Address{Kind: KindLAN, Host: "192.168.1.10", Interface: "en0"},
		Address{Kind: KindVPN, Host: "100.90.0.1", Interface: "utun9"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}

func TestListLoopbackOnly(t *testing.T) {
	inject(t, []Interface{loiface("127.0.0.1/8")}, "")
	got := List("", "")
	want := addrs(Address{Kind: KindLocal, Host: "127.0.0.1"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}

func TestListConfiguredDomainAndIPv6(t *testing.T) {
	inject(t, []Interface{iface("en0", "192.168.1.20/24")}, "192.168.1.20")
	for _, c := range []struct {
		name         string
		externalURL  string
		wantKind     Kind
		wantHost     string
		wantIfaceNil bool
	}{
		{"域名", "review.example.com", KindConfigured, "review.example.com", false},
		{"IPv6", "fd00::1", KindConfigured, "fd00::1", false},
	} {
		got := List(c.externalURL, "")
		if len(got) == 0 || got[0].Kind != c.wantKind || got[0].Host != c.wantHost {
			t.Fatalf("%s: 首地址 = %+v, want %s %s", c.name, got, c.wantKind, c.wantHost)
		}
		if !c.wantIfaceNil && got[0].Interface != "" {
			t.Fatalf("%s: configured 地址不应带网卡", c.name)
		}
	}

	// configured 与探测重复:去重留靠前的 configured
	inject(t, []Interface{iface("en0", "192.168.1.20/24")}, "192.168.1.20")
	got := List("192.168.1.20", "")
	if len(got) != 2 || got[0].Kind != KindConfigured || got[1].Kind != KindLocal {
		t.Fatalf("重复 host 应去重留 configured: %+v", got)
	}
}

func TestListListenAddr(t *testing.T) {
	ifaces := []Interface{
		loiface("127.0.0.1/8"),
		iface("en0", "192.168.1.20/24"),
		iface("utun8", "100.100.1.5/32"),
	}
	cases := []struct {
		name       string
		listenAddr string
		external   string
		want       []Address
	}{
		{
			name:       "空串=全部",
			listenAddr: "",
			want: addrs(
				Address{Kind: KindLocal, Host: "127.0.0.1"},
				Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"},
				Address{Kind: KindVPN, Host: "100.100.1.5", Interface: "utun8"},
			),
		},
		{
			name:       "0.0.0.0=全部",
			listenAddr: "0.0.0.0",
			want: addrs(
				Address{Kind: KindLocal, Host: "127.0.0.1"},
				Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"},
				Address{Kind: KindVPN, Host: "100.100.1.5", Interface: "utun8"},
			),
		},
		{
			name:       "::=全部",
			listenAddr: "::",
			want: addrs(
				Address{Kind: KindLocal, Host: "127.0.0.1"},
				Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"},
				Address{Kind: KindVPN, Host: "100.100.1.5", Interface: "utun8"},
			),
		},
		{
			name:       "回环=只有本机",
			listenAddr: "127.0.0.1",
			want:       addrs(Address{Kind: KindLocal, Host: "127.0.0.1"}),
		},
		{
			name:       "回环IPv6=只有本机",
			listenAddr: "::1",
			want:       addrs(Address{Kind: KindLocal, Host: "127.0.0.1"}),
		},
		{
			name:       "具体私网IP=只有该地址",
			listenAddr: "192.168.1.20",
			want:       addrs(Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"}),
		},
		{
			name:       "具体CGNAT IP=按vpn归类",
			listenAddr: "100.100.1.5",
			want:       addrs(Address{Kind: KindVPN, Host: "100.100.1.5", Interface: "utun8"}),
		},
		{
			name:       "具体IP加configured",
			listenAddr: "192.168.1.20",
			external:   "review.example.com",
			want: addrs(
				Address{Kind: KindConfigured, Host: "review.example.com"},
				Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"},
			),
		},
	}
	for _, c := range cases {
		inject(t, ifaces, "192.168.1.20")
		got := List(c.external, c.listenAddr)
		if !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%s: List = %+v, want %+v", c.name, got, c.want)
		}
	}
}

// 枚举失败:只剩 local,不报错(实时枚举失败不拦提交)。
func TestListEnumFailureKeepsLocal(t *testing.T) {
	oldEnum, oldRoute := EnumInterfaces, DefaultRouteIP
	EnumInterfaces = func() ([]Interface, error) { return nil, errors.New("枚举失败") }
	DefaultRouteIP = func() (net.IP, error) { return nil, errors.New("无路由") }
	t.Cleanup(func() { EnumInterfaces, DefaultRouteIP = oldEnum, oldRoute })

	got := List("", "")
	want := addrs(Address{Kind: KindLocal, Host: "127.0.0.1"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}

func TestKindLabelHint(t *testing.T) {
	cases := []struct {
		kind  Kind
		label string
		hint  string
	}{
		{KindConfigured, "固定地址", "配置文件里指定的 external_url"},
		{KindLocal, "本机", "在运行 mockit 的这台电脑上打开"},
		{KindLAN, "局域网", "手机或其他电脑,连同一个 Wi-Fi / 路由器"},
		{KindVPN, "虚拟局域网", "不在同一网络时用,设备要登录同一个虚拟局域网(NetBird / Tailscale 等)"},
	}
	for _, c := range cases {
		if got := c.kind.Label(); got != c.label {
			t.Errorf("%s.Label() = %q, want %q", c.kind, got, c.label)
		}
		if got := c.kind.Hint(); got != c.hint {
			t.Errorf("%s.Hint() = %q, want %q", c.kind, got, c.hint)
		}
	}
}

func TestURL(t *testing.T) {
	cases := []struct {
		name string
		a    Address
		port int
		path string
		want string
	}{
		{"基础", Address{Host: "192.168.1.20"}, 8321, "", "http://192.168.1.20:8321"},
		{"带路径", Address{Host: "192.168.1.20"}, 8321, "/s/abc123", "http://192.168.1.20:8321/s/abc123"},
		{"路径补斜杠", Address{Host: "192.168.1.20"}, 8321, "s/abc123", "http://192.168.1.20:8321/s/abc123"},
		{"IPv6加方括号", Address{Host: "fd00::1"}, 8321, "/s/a", "http://[fd00::1]:8321/s/a"},
		{"域名", Address{Host: "review.example.com"}, 9000, "", "http://review.example.com:9000"},
	}
	for _, c := range cases {
		if got := URL(c.a, c.port, c.path); got != c.want {
			t.Errorf("%s: URL = %q, want %q", c.name, got, c.want)
		}
	}
}

// down 网卡整体跳过(地址可能已随 Wi-Fi 断开失效)。
func TestListSkipsDownInterface(t *testing.T) {
	inject(t, []Interface{
		downiface("en0", "192.168.1.20/24"),
		iface("en1", "10.0.0.5/8"),
	}, "")
	got := List("", "")
	want := addrs(
		Address{Kind: KindLocal, Host: "127.0.0.1"},
		Address{Kind: KindLAN, Host: "10.0.0.5", Interface: "en1"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}

// 链路本地 169.254/16 与公网地址不列出。
func TestListSkipsLinkLocalAndPublic(t *testing.T) {
	inject(t, []Interface{
		iface("en0", "169.254.9.9/16", "8.8.8.8/32", "192.168.1.20/24"),
	}, "192.168.1.20")
	got := List("", "")
	want := addrs(
		Address{Kind: KindLocal, Host: "127.0.0.1"},
		Address{Kind: KindLAN, Host: "192.168.1.20", Interface: "en0"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("List = %+v, want %+v", got, want)
	}
}
