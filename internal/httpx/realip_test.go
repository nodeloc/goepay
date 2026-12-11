package httpx

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func prefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func TestRealIP(t *testing.T) {
	trusted := prefixes("127.0.0.1/32", "10.0.0.0/8", "::1/128", "fd00::/8")
	cases := []struct {
		name    string
		trusted []netip.Prefix
		remote  string
		xff     []string
		xreal   string
		want    string
	}{
		{"无代理头", trusted, "198.51.100.7:1234", nil, "", "198.51.100.7"},
		{"对端不可信：伪造的 XFF 被忽略", trusted, "198.51.100.7:1234", []string{"192.0.2.34"}, "", "198.51.100.7"},
		{"对端不可信：伪造的 X-Real-IP 被忽略", trusted, "198.51.100.7:1234", nil, "192.0.2.34", "198.51.100.7"},
		{"未配置可信代理：一律用 RemoteAddr", nil, "127.0.0.1:1234", []string{"192.0.2.34"}, "192.0.2.78", "127.0.0.1"},
		{"可信代理 + 单个 XFF", trusted, "127.0.0.1:1234", []string{"203.0.113.9"}, "", "203.0.113.9"},
		{"客户端在 XFF 左侧伪造：取最右侧不可信地址", trusted, "127.0.0.1:1234", []string{"192.0.2.11, 203.0.113.9"}, "", "203.0.113.9"},
		{"多级可信代理被跳过", trusted, "127.0.0.1:1234", []string{"192.0.2.66, 203.0.113.9, 10.0.0.5, 10.0.0.6"}, "", "203.0.113.9"},
		{"多个 XFF 头按顺序拼接", trusted, "10.1.2.3:80", []string{"192.0.2.66", "203.0.113.9, 10.0.0.5"}, "", "203.0.113.9"},
		{"XFF 全部可信：取最左侧", trusted, "127.0.0.1:1234", []string{"10.0.0.1, 10.0.0.2"}, "", "10.0.0.1"},
		{"XFF 优先于 X-Real-IP", trusted, "127.0.0.1:1234", []string{"203.0.113.9"}, "192.0.2.84", "203.0.113.9"},
		{"仅 X-Real-IP", trusted, "127.0.0.1:1234", nil, "203.0.113.10", "203.0.113.10"},
		{"X-Real-IP 非法：回落对端", trusted, "127.0.0.1:1234", nil, "not-an-ip", "127.0.0.1"},
		{"XFF 最右侧非法：回落对端", trusted, "127.0.0.1:1234", []string{"203.0.113.9, garbage"}, "", "127.0.0.1"},
		{"XFF 中间非法：停在已确认的一跳", trusted, "127.0.0.1:1234", []string{"203.0.113.9, <script>, 10.0.0.5"}, "", "10.0.0.5"},
		{"XFF 带端口与空白", trusted, "127.0.0.1:1234", []string{"  203.0.113.9:5555 "}, "", "203.0.113.9"},
		{"XFF 中的 IPv6 带方括号", trusted, "127.0.0.1:1234", []string{"[2001:db8::1]:443"}, "", "2001:db8::1"},
		{"IPv6 对端", trusted, "[2001:db8::7]:1234", []string{"192.0.2.34"}, "", "2001:db8::7"},
		{"IPv6 可信代理", trusted, "[::1]:1234", []string{"203.0.113.9"}, "", "203.0.113.9"},
		{"IPv4-mapped 对端还原为 IPv4 后匹配可信网段", trusted, "[::ffff:127.0.0.1]:1234", []string{"203.0.113.9"}, "", "203.0.113.9"},
		{"IPv4-mapped 对端不可信时输出 IPv4 形式", trusted, "[::ffff:198.51.100.7]:1234", []string{"192.0.2.34"}, "", "198.51.100.7"},
		{"XFF 中的 IPv4-mapped 还原", trusted, "127.0.0.1:1234", []string{"::ffff:203.0.113.9"}, "", "203.0.113.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			h := RealIP(tc.trusted)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = ClientIP(r) }))
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tc.remote
			for _, v := range tc.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			if tc.xreal != "" {
				req.Header.Set("X-Real-IP", tc.xreal)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			if got != tc.want {
				t.Fatalf("ClientIP=%q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestClientIPWithoutMiddleware(t *testing.T) {
	cases := map[string]string{
		"198.51.100.7:1234":        "198.51.100.7",
		"[2001:db8::1]:80":         "2001:db8::1",
		"[::ffff:198.51.100.7]:80": "198.51.100.7",
		"198.51.100.8":             "198.51.100.8",
		"@":                        "@", // 无法解析时原样返回（单元测试里的假地址），不 panic
	}
	for remote, want := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = remote
		req.Header.Set("X-Forwarded-For", "192.0.2.34") // 未挂中间件时代理头一律无效
		if got := ClientIP(req); got != want {
			t.Errorf("RemoteAddr=%q → %q，期望 %q", remote, got, want)
		}
	}
}
