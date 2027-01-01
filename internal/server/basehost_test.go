package server

// base_host 测试(兼容旧版 MCP):选取优先级 external_url > vpn > lan >
// 127.0.0.1,且随 listenAddr 约束;Serve 级验证真实写入 server.lock。
// 地址枚举一律注入,单测不依赖真实网卡。

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mockit/internal/config"
	"mockit/internal/lifecycle"
	"mockit/internal/netaddr"
)

// TestPickBaseHost 覆盖选取优先级与 listenAddr 约束。
func TestPickBaseHost(t *testing.T) {
	cases := []struct {
		name       string
		external   string
		listenAddr string
		list       []netaddr.Address
		want       string
	}{
		{
			name:     "external_url最高",
			external: "review.example.com",
			list: []netaddr.Address{
				{Kind: netaddr.KindConfigured, Host: "review.example.com"},
				{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
				{Kind: netaddr.KindLAN, Host: "192.168.1.20"},
				{Kind: netaddr.KindVPN, Host: "100.64.1.2"},
			},
			want: "review.example.com",
		},
		{
			name: "vpn优先于lan",
			list: []netaddr.Address{
				{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
				{Kind: netaddr.KindLAN, Host: "192.168.1.20"},
				{Kind: netaddr.KindVPN, Host: "100.64.1.2"},
				{Kind: netaddr.KindVPN, Host: "100.64.9.9"},
			},
			want: "100.64.1.2",
		},
		{
			name: "无vpn取第一个lan",
			list: []netaddr.Address{
				{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
				{Kind: netaddr.KindLAN, Host: "192.168.1.20"},
				{Kind: netaddr.KindLAN, Host: "10.0.0.5"},
			},
			want: "192.168.1.20",
		},
		{
			name: "只剩local回退127",
			list: []netaddr.Address{
				{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
			},
			want: "127.0.0.1",
		},
		{
			name:       "回环监听只有本机",
			listenAddr: "127.0.0.1",
			list: []netaddr.Address{
				{Kind: netaddr.KindConfigured, Host: "review.example.com"},
				{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
			},
			want: "review.example.com",
		},
		{
			name:       "回环监听无配置回退127",
			listenAddr: "127.0.0.1",
			list: []netaddr.Address{
				{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
			},
			want: "127.0.0.1",
		},
		{
			name:       "具体IP监听取该地址",
			listenAddr: "192.168.1.20",
			list: []netaddr.Address{
				{Kind: netaddr.KindConfigured, Host: "review.example.com"},
				{Kind: netaddr.KindLAN, Host: "192.168.1.20"},
			},
			want: "review.example.com",
		},
		{
			name:       "具体IP监听无配置取该IP",
			listenAddr: "192.168.1.20",
			list: []netaddr.Address{
				{Kind: netaddr.KindLAN, Host: "192.168.1.20"},
			},
			want: "192.168.1.20",
		},
	}
	for _, c := range cases {
		old := listAddresses
		listAddresses = func(string, string) []netaddr.Address { return c.list }
		func() {
			defer func() { listAddresses = old }()
			if got := pickBaseHost(c.external, c.listenAddr); got != c.want {
				t.Errorf("%s: pickBaseHost = %q, want %q", c.name, got, c.want)
			}
		}()
		listAddresses = old
	}
}

// serveUntilList 起一个真实 serve(注入地址枚举),等 lock 写好即返回;
// 测试收尾自动 shutdown 并等 Serve 返回。
func serveUntilList(t *testing.T, cfg *config.Config, list func() []netaddr.Address) *lifecycle.Lock {
	t.Helper()
	old := listAddresses
	listAddresses = func(string, string) []netaddr.Address { return list() }
	t.Cleanup(func() { listAddresses = old })
	codeCh := make(chan int, 1)
	go func() { codeCh <- Serve(cfg) }()
	t.Cleanup(func() {
		if lk, err := lifecycle.ReadLock(cfg.DataDir); err == nil {
			shutdownReq(t, lk.Port, lk.Token)
		}
		select {
		case <-codeCh:
		case <-time.After(10 * time.Second):
			t.Error("Serve 未在 shutdown 后退出")
		}
	})
	return waitLock(t, cfg.DataDir, 10*time.Second)
}

func baseHostCfg(t *testing.T, externalURL, addr string) *config.Config {
	t.Helper()
	return &config.Config{
		Port: freeDriftBase(t), Addr: addr, DataDir: t.TempDir(),
		ExternalURL:       externalURL,
		PageRetentionDays: 14, DecisionRetentionD: 90,
	}
}

// external_url 已在启动时校验,优先写入 lock(旧 MCP 拿它拼链接)。
func TestServeExternalURLWins(t *testing.T) {
	cfg := baseHostCfg(t, "review.example.com", "127.0.0.1")
	lk := serveUntilList(t, cfg, func() []netaddr.Address {
		return []netaddr.Address{
			{Kind: netaddr.KindConfigured, Host: "review.example.com"},
			{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
		}
	})
	if lk.BaseHost != "review.example.com" {
		t.Fatalf("lock.base_host = %q, want external_url", lk.BaseHost)
	}
}

// 未配置 external_url 时 vpn 优先于 lan(手机最可能经虚拟局域网可达)。
func TestServeVPNPreferredOverLAN(t *testing.T) {
	cfg := baseHostCfg(t, "", "0.0.0.0")
	lk := serveUntilList(t, cfg, func() []netaddr.Address {
		return []netaddr.Address{
			{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
			{Kind: netaddr.KindLAN, Host: "192.168.1.20"},
			{Kind: netaddr.KindVPN, Host: "100.64.1.2"},
		}
	})
	if lk.BaseHost != "100.64.1.2" {
		t.Fatalf("lock.base_host = %q, want 第一个 vpn 100.64.1.2", lk.BaseHost)
	}
}

// 无 vpn 时取第一个 lan;server 照常启动(不再“歧义留空”)。
func TestServeLANFallback(t *testing.T) {
	cfg := baseHostCfg(t, "", "0.0.0.0")
	lk := serveUntilList(t, cfg, func() []netaddr.Address {
		return []netaddr.Address{
			{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
			{Kind: netaddr.KindLAN, Host: "192.168.1.20"},
		}
	})
	if lk.BaseHost != "192.168.1.20" {
		t.Fatalf("lock.base_host = %q, want 第一个 lan", lk.BaseHost)
	}
	resp, err := localClient().Get(fmt.Sprintf("http://127.0.0.1:%d/ping", lk.Port))
	if err != nil {
		t.Fatalf("server 应照常启动: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ping 状态 = %d, want 200", resp.StatusCode)
	}
}

// external_url 允许裸 IPv6,原样写入 lock(方括号序列化属 URL 拼接层)。
func TestServeIPv6ExternalURLAsBaseHost(t *testing.T) {
	cfg := baseHostCfg(t, "fd00::1", "127.0.0.1")
	lk := serveUntilList(t, cfg, func() []netaddr.Address {
		return []netaddr.Address{
			{Kind: netaddr.KindConfigured, Host: "fd00::1"},
			{Kind: netaddr.KindLocal, Host: "127.0.0.1"},
		}
	})
	if lk.BaseHost != "fd00::1" {
		t.Fatalf("lock.base_host = %q, want fd00::1", lk.BaseHost)
	}
}

// 非法 external_url(scheme/端口/方括号)启动即报配置错误,退出码 1,
// 不触碰 store/端口/实例锁。
func TestServeRejectsInvalidExternalURL(t *testing.T) {
	for _, bad := range []string{"host:8321", "http://host", "https://host", "[fd00::1]", "bad host"} {
		dataDir := t.TempDir()
		cfg := &config.Config{
			Port: 1, Addr: "127.0.0.1", DataDir: dataDir, ExternalURL: bad,
			PageRetentionDays: 14, DecisionRetentionD: 90,
		}
		if code := Serve(cfg); code != 1 {
			t.Fatalf("external_url=%q 应以退出码 1 拒绝启动, 得 %d", bad, code)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "server.lock")); !os.IsNotExist(err) {
			t.Fatalf("external_url=%q 拒绝启动时不得留下 server.lock: %v", bad, err)
		}
		if _, err := os.Stat(filepath.Join(dataDir, "logs")); !os.IsNotExist(err) {
			t.Fatalf("external_url=%q 拒绝启动时不得先建日志目录: %v", bad, err)
		}
	}
}
