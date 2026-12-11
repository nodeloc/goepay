package httpx

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsPublicAddr(t *testing.T) {
	blocked := map[string]string{
		// IPv4
		"0.0.0.0":         "未指定地址",
		"0.1.2.3":         "0.0.0.0/8",
		"10.0.0.1":        "私网 10/8",
		"10.255.255.255":  "私网 10/8 上界",
		"100.64.0.1":      "CGNAT",
		"100.127.255.255": "CGNAT 上界",
		"127.0.0.1":       "回环",
		"127.255.255.254": "回环段内任意地址",
		"169.254.169.254": "链路本地（云元数据）",
		"172.16.0.1":      "私网 172.16/12",
		"172.31.255.255":  "私网 172.16/12 上界",
		"192.0.0.1":       "192.0.0.0/24",
		"192.0.2.1":       "TEST-NET-1",
		"192.88.99.1":     "6to4 中继任播",
		"192.168.0.1":     "私网 192.168/16",
		"192.168.255.255": "私网 192.168/16 上界",
		"198.18.0.1":      "基准测试",
		"198.19.255.255":  "基准测试上界",
		"198.51.100.1":    "TEST-NET-2",
		"203.0.113.1":     "TEST-NET-3",
		"224.0.0.1":       "组播",
		"239.255.255.255": "组播上界",
		"240.0.0.1":       "保留",
		"255.255.255.255": "广播",
		// IPv6
		"::":                     "未指定地址",
		"::1":                    "回环",
		"::ffff:127.0.0.1":       "IPv4-mapped 回环",
		"::ffff:10.0.0.1":        "IPv4-mapped 私网",
		"::ffff:169.254.169.254": "IPv4-mapped 链路本地",
		"::127.0.0.1":            "IPv4-compatible 回环",
		"::10.0.0.1":             "IPv4-compatible 私网",
		"64:ff9b::7f00:1":        "NAT64 内嵌回环",
		"64:ff9b::a00:1":         "NAT64 内嵌私网",
		"64:ff9b:1::1":           "本地 NAT64 前缀",
		"100::1":                 "丢弃前缀",
		"2001::1":                "Teredo",
		"2001:10::1":             "ORCHID",
		"2001:db8::1":            "文档段",
		"2001:db8:ffff::1":       "文档段内任意地址",
		"3fff::1":                "文档段（新）",
		"2002:7f00:1::1":         "6to4 内嵌回环",
		"2002:c0a8:101::1":       "6to4 内嵌私网",
		"fc00::1":                "ULA",
		"fd12:3456:789a::1":      "ULA",
		"fe80::1":                "链路本地",
		"febf::1":                "链路本地上界",
		"fec0::1":                "站点本地（已废弃）",
		"ff02::1":                "组播",
		"ff0e::1":                "全局组播",
		"4000::1":                "未分配（非全球单播）",
		"fe80::1%eth0":           "带 zone 的地址",
	}
	for s, why := range blocked {
		addr, err := netip.ParseAddr(s)
		if err != nil {
			t.Fatalf("测试数据错误 %q：%v", s, err)
		}
		if IsPublicAddr(addr) {
			t.Errorf("%s（%s）应被拒绝", s, why)
		}
	}
	if IsPublicAddr(netip.Addr{}) {
		t.Error("零值地址应被拒绝")
	}

	// 各保留段两侧紧邻的地址属于公网
	public := []string{
		"1.0.0.0", "9.255.255.255", "11.0.0.0",
		"100.63.255.255", "100.128.0.0",
		"126.255.255.255", "128.0.0.0",
		"169.253.255.255", "169.255.0.0",
		"172.15.255.255", "172.32.0.0",
		"191.255.255.255", "192.0.1.0", "192.0.3.0",
		"192.88.98.255", "192.88.100.0",
		"192.167.255.255", "192.169.0.0",
		"198.17.255.255", "198.20.0.0",
		"198.51.99.255", "198.51.101.0",
		"203.0.112.255", "203.0.114.0",
		"223.255.255.255",
		"::ffff:11.0.0.1",  // IPv4-mapped 公网
		"64:ff9b::b00:1",   // NAT64 内嵌公网
		"2002:b00:1::1",    // 6to4 内嵌公网
		"2001:200::1",      // 2001::/23 之外
		"2001:db7:ffff::1", // 文档段下界之外
		"2001:db9::1",      // 文档段上界之外
		"2400::1", "2600::1", "2a00::1", "3ffe::1",
	}
	for _, s := range public {
		if !IsPublicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s 应视为公网地址", s)
		}
	}
}

func TestCheckURL(t *testing.T) {
	good := []string{"http://shop.example.com/notify", "https://shop.example.com:8443/x?a=1", "http://[2001:db8::1]/x", "HTTPS://shop.example.com/"}
	for _, s := range good {
		if err := CheckURL(s); err != nil {
			t.Errorf("%q 应通过：%v", s, err)
		}
	}
	bad := []string{
		"", "shop.example.com", "ftp://shop.example.com/", "file:///etc/passwd", "gopher://127.0.0.1:6379/_INFO",
		"dict://127.0.0.1:11211/", "http://", "http:///x", "http://user@shop.example.com/", "https://u:p@shop.example.com/",
		"http://shop.example.com/a b", "http://shop.example.com/\r\nX: y", "http://" + strings.Repeat("a", 2100),
		"javascript:alert(1)", "//shop.example.com/x",
	}
	for _, s := range bad {
		if err := CheckURL(s); err == nil {
			t.Errorf("%q 应被拒绝", s)
		}
	}
}

func TestDialControl(t *testing.T) {
	strict := dialControl(false)
	for _, addr := range []string{
		"127.0.0.1:80", "10.0.0.8:443", "169.254.169.254:80", "192.168.1.1:8080", "100.64.0.1:80", "0.0.0.0:80",
		"[::1]:80", "[fe80::1]:80", "[fd00::1]:443", "[::ffff:127.0.0.1]:80", "[64:ff9b::7f00:1]:80", "[2001:db8::1]:80",
	} {
		network := "tcp4"
		if strings.HasPrefix(addr, "[") {
			network = "tcp6"
		}
		if err := strict(network, addr, nil); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("%s 应被拨号校验拒绝：%v", addr, err)
		}
	}
	for _, addr := range []string{"11.0.0.1:443", "172.32.0.1:80"} {
		if err := strict("tcp4", addr, nil); err != nil {
			t.Errorf("%s 应放行：%v", addr, err)
		}
	}
	if err := strict("tcp6", "[2600::1]:443", nil); err != nil {
		t.Errorf("公网 IPv6 应放行：%v", err)
	}
	// 非 TCP 与无法识别的地址一律拒绝
	if err := strict("udp4", "11.0.0.1:53", nil); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("非 TCP 应拒绝：%v", err)
	}
	if err := strict("unix", "/var/run/docker.sock", nil); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("unix socket 应拒绝：%v", err)
	}
	if err := strict("tcp4", "localhost:80", nil); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("未解析的主机名应拒绝：%v", err)
	}
	// AllowPrivate：内网放行，但仍只允许 TCP
	loose := dialControl(true)
	if err := loose("tcp4", "127.0.0.1:80", nil); err != nil {
		t.Errorf("AllowPrivate 下回环应放行：%v", err)
	}
	if err := loose("unix", "/tmp/x.sock", nil); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("AllowPrivate 下仍不允许 unix socket：%v", err)
	}
}

func redirectReq(t *testing.T, raw string) *http.Request {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Request{Method: "GET", URL: u}
}

func TestCheckRedirect(t *testing.T) {
	via := func(n int) []*http.Request { return make([]*http.Request, n) }
	strict := checkRedirect(false, 3)

	// 公网 → 内网的跳转被拒
	for _, target := range []string{
		"http://127.0.0.1/admin", "http://10.0.0.5:8080/", "http://169.254.169.254/latest/meta-data/",
		"http://[::1]:6379/", "http://[::ffff:10.0.0.1]/", "http://192.168.1.1/",
	} {
		if err := strict(redirectReq(t, target), via(1)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("跳转到 %s 应被拒：%v", target, err)
		}
	}
	// 跳到非 http(s) 协议 / 带账号口令的地址被拒
	for _, target := range []string{"ftp://shop.example.com/x", "file:///etc/passwd", "gopher://shop.example.com/", "https://u:p@shop.example.com/"} {
		if err := strict(redirectReq(t, target), via(1)); err == nil {
			t.Errorf("跳转到 %s 应被拒", target)
		}
	}
	// 域名目标在这里放行（实际 IP 由拨号校验把关）
	if err := strict(redirectReq(t, "https://shop.example.com/next"), via(1)); err != nil {
		t.Errorf("域名跳转应交给拨号校验：%v", err)
	}
	// 次数上限：第 1~3 次跳转放行，第 4 次拒绝
	if err := strict(redirectReq(t, "https://shop.example.com/3"), via(3)); err != nil {
		t.Errorf("第 3 次跳转应放行：%v", err)
	}
	if err := strict(redirectReq(t, "https://shop.example.com/4"), via(4)); !errors.Is(err, ErrTooManyRedirects) {
		t.Errorf("第 4 次跳转应超限：%v", err)
	}
	// 负数：不跟随跳转
	if err := checkRedirect(false, -1)(redirectReq(t, "https://shop.example.com/"), via(1)); err != http.ErrUseLastResponse {
		t.Errorf("禁止跳转应返回 ErrUseLastResponse：%v", err)
	}
	// AllowPrivate：内网 IP 字面量放行，协议限制仍在
	loose := checkRedirect(true, 3)
	if err := loose(redirectReq(t, "http://127.0.0.1/x"), via(1)); err != nil {
		t.Errorf("AllowPrivate 下应放行：%v", err)
	}
	if err := loose(redirectReq(t, "file:///etc/passwd"), via(1)); err == nil {
		t.Error("AllowPrivate 下仍只允许 http(s)")
	}
}

func TestSafeClientBlocksLoopbackServer(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("success"))
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))

	strict := NewSafeClient(SafeClientOptions{Timeout: 3 * time.Second})
	// 各种指向回环的写法：点分十进制、localhost、十进制整数、十六进制、八进制、缩写、IPv6 映射
	targets := []string{
		srv.URL + "/notify",
		"http://localhost:" + port + "/",
		"http://2130706433:" + port + "/",
		"http://0x7f.1:" + port + "/",
		"http://0x7f000001:" + port + "/",
		"http://0177.0.0.1:" + port + "/",
		"http://127.1:" + port + "/",
		"http://0:" + port + "/",
		"http://0.0.0.0:" + port + "/",
		"http://[::ffff:127.0.0.1]:" + port + "/",
		"http://[::ffff:7f00:1]:" + port + "/",
		"http://[::1]:" + port + "/",
	}
	for _, target := range targets {
		resp, err := strict.Get(target)
		if err == nil {
			resp.Body.Close()
			t.Errorf("%s 不应可达", target)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("默认配置下回环服务器被访问了 %d 次", n)
	}
	// 直接的 IP 字面量：错误可用 errors.Is 识别
	if _, err := strict.Get(srv.URL); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("应返回 ErrBlockedAddress：%v", err)
	}

	// AllowPrivate 下可达
	loose := NewSafeClient(SafeClientOptions{AllowPrivate: true, Timeout: 3 * time.Second})
	resp, err := loose.Get(srv.URL + "/notify")
	if err != nil {
		t.Fatalf("AllowPrivate 下应可达：%v", err)
	}
	body, _ := ReadBody(resp, 4)
	resp.Body.Close()
	if string(body) != "succ" || hits.Load() != 1 {
		t.Fatalf("ReadBody 应只读前 4 字节：%q hits=%d", body, hits.Load())
	}
}

func TestSafeClientRedirectLimits(t *testing.T) {
	var hops atomic.Int32
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/loop/", func(w http.ResponseWriter, r *http.Request) {
		n := hops.Add(1)
		http.Redirect(w, r, fmt.Sprintf("%s/loop/%d", srv.URL, n), http.StatusFound)
	})
	mux.HandleFunc("/once", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/done", http.StatusFound)
	})
	mux.HandleFunc("/done", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("success")) })
	mux.HandleFunc("/to-file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "file:///etc/passwd")
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/to-userinfo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", strings.Replace(srv.URL, "http://", "http://u:p@", 1)+"/done")
		w.WriteHeader(http.StatusFound)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	// 正常跳转可跟随
	c := NewSafeClient(SafeClientOptions{AllowPrivate: true, MaxRedirects: 2, Timeout: 3 * time.Second})
	resp, err := c.Get(srv.URL + "/once")
	if err != nil {
		t.Fatalf("单次跳转应成功：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d", resp.StatusCode)
	}

	// 跳转超过上限报错：MaxRedirects=2 → 初始请求 + 2 次跳转 = 服务器最多被访问 3 次
	hops.Store(0)
	_, err = c.Get(srv.URL + "/loop/0")
	if !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("应返回 ErrTooManyRedirects：%v", err)
	}
	if n := hops.Load(); n != 3 {
		t.Fatalf("应在第 3 次跳转前停止，实际请求 %d 次", n)
	}

	// 默认上限 3
	hops.Store(0)
	def := NewSafeClient(SafeClientOptions{AllowPrivate: true, Timeout: 3 * time.Second})
	if _, err := def.Get(srv.URL + "/loop/0"); !errors.Is(err, ErrTooManyRedirects) || hops.Load() != 4 {
		t.Fatalf("默认上限应为 3：err=%v hops=%d", err, hops.Load())
	}

	// 负数：不跟随，直接拿到 302
	hops.Store(0)
	none := NewSafeClient(SafeClientOptions{AllowPrivate: true, MaxRedirects: -1, Timeout: 3 * time.Second})
	resp, err = none.Get(srv.URL + "/loop/0")
	if err != nil {
		t.Fatalf("禁止跳转时应返回 3xx 响应：%v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || hops.Load() != 1 {
		t.Fatalf("status=%d hops=%d", resp.StatusCode, hops.Load())
	}

	// 跳到 file:// 或带账号口令的地址：即使 AllowPrivate 也拒绝
	for _, p := range []string{"/to-file", "/to-userinfo"} {
		if resp, err := c.Get(srv.URL + p); err == nil {
			resp.Body.Close()
			t.Errorf("%s 的跳转应被拒绝", p)
		}
	}

	// 严格模式下：服务端跳转到内网地址被拒（这里初始地址本身就是回环，所以用 checkRedirect 的单测覆盖「公网→内网」）
}

func TestSafeClientConfig(t *testing.T) {
	c := NewSafeClient(SafeClientOptions{})
	if c.Timeout != 10*time.Second {
		t.Fatalf("默认超时应为 10s：%v", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatal("Transport 类型不符")
	}
	if tr.Proxy != nil {
		t.Fatal("不得使用环境代理")
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion < tls.VersionTLS12 || tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("TLS 最低 1.2 且必须校验证书")
	}
	if tr.DialContext == nil || c.CheckRedirect == nil {
		t.Fatal("必须自定义拨号与跳转校验")
	}
	if NewSafeClient(SafeClientOptions{Timeout: 2 * time.Second}).Timeout != 2*time.Second {
		t.Fatal("自定义超时未生效")
	}
}

// 环境变量里配置了代理也不会经代理访问（否则校验的是代理地址而不是真实目标）。
func TestSafeClientIgnoresEnvProxy(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxyHits.Add(1) }))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("direct")) }))
	defer target.Close()

	c := NewSafeClient(SafeClientOptions{AllowPrivate: true, Timeout: 3 * time.Second})
	resp, err := c.Get(target.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := ReadBody(resp, 100)
	resp.Body.Close()
	if string(body) != "direct" || proxyHits.Load() != 0 {
		t.Fatalf("应直连目标：body=%q proxyHits=%d", body, proxyHits.Load())
	}
}
