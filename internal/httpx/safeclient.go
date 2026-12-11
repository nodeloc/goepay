package httpx

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// ErrBlockedAddress 表示目标地址不是公网地址（回环、内网、链路本地、保留段等），请求被拒绝。
var ErrBlockedAddress = errors.New("httpx: 目标地址不允许访问")

// ErrTooManyRedirects 表示跳转次数超过上限。
var ErrTooManyRedirects = errors.New("httpx: 跳转次数过多")

// SafeClientOptions 配置防 SSRF 的 HTTP 客户端。
type SafeClientOptions struct {
	AllowPrivate bool          // 允许访问内网/回环等非公网地址（仅开发测试）
	Timeout      time.Duration // 整个请求的超时，默认 10s
	MaxRedirects int           // 最多跟随的跳转次数：0 用默认值 3；负数表示不跟随跳转（直接返回 3xx 响应）
	DialTimeout  time.Duration // 建连超时，默认 5s
}

const (
	defaultSafeTimeout   = 10 * time.Second
	defaultDialTimeout   = 5 * time.Second
	defaultMaxRedirects  = 3
	defaultSafeIdleConns = 64
)

// NewSafeClient 创建用于请求「用户提供的 URL」（商户 notify_url 等）的 HTTP 客户端。
//
// 防护要点：
//   - 在 net.Dialer.Control 里校验**实际要连接的 IP**（DNS 解析之后、connect 之前），
//     因此域名解析到内网、DNS rebinding、十进制/十六进制 IP 写法都无法绕过；
//   - 只允许 http/https，URL 不得带账号口令；每一次跳转都重新校验，跳转次数有上限；
//   - 不使用环境变量里的代理（否则校验的是代理地址而不是真实目标）；
//   - TLS 最低 1.2。
//
// 返回的客户端可并发复用。响应体大小由调用方限制（见 ReadBody）。
func NewSafeClient(opts SafeClientOptions) *http.Client {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultSafeTimeout
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = defaultDialTimeout
	}
	if opts.MaxRedirects == 0 {
		opts.MaxRedirects = defaultMaxRedirects
	}
	dialer := &net.Dialer{
		Timeout:   opts.DialTimeout,
		KeepAlive: 30 * time.Second,
		Control:   dialControl(opts.AllowPrivate),
	}
	tr := &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    opts.DialTimeout,
		ResponseHeaderTimeout:  opts.Timeout,
		ExpectContinueTimeout:  time.Second,
		MaxIdleConns:           defaultSafeIdleConns,
		MaxIdleConnsPerHost:    4,
		IdleConnTimeout:        60 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
	return &http.Client{
		Transport:     tr,
		Timeout:       opts.Timeout,
		CheckRedirect: checkRedirect(opts.AllowPrivate, opts.MaxRedirects),
	}
}

// dialControl 返回拨号前的校验函数：address 是已解析的 "IP:端口"。
func dialControl(allowPrivate bool) func(network, address string, _ syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		if network != "tcp4" && network != "tcp6" {
			return fmt.Errorf("%w：不支持的网络类型 %s", ErrBlockedAddress, network)
		}
		if allowPrivate {
			return nil
		}
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("%w：无法识别的地址", ErrBlockedAddress)
		}
		if !IsPublicAddr(ap.Addr()) {
			return fmt.Errorf("%w：%s 不是公网地址", ErrBlockedAddress, ap.Addr().Unmap())
		}
		return nil
	}
}

// checkRedirect 返回跳转校验函数：限制次数，并对每一跳重新做 URL 校验。
// 目标主机是 IP 字面量时在这里提前拒绝；是域名时由拨号校验兜底。
func checkRedirect(allowPrivate bool, maxRedirects int) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if maxRedirects < 0 {
			return http.ErrUseLastResponse
		}
		if len(via) > maxRedirects {
			return ErrTooManyRedirects
		}
		if err := CheckURL(req.URL.String()); err != nil {
			return err
		}
		if !allowPrivate {
			if addr, err := netip.ParseAddr(req.URL.Hostname()); err == nil && !IsPublicAddr(addr) {
				return fmt.Errorf("%w：跳转目标 %s 不是公网地址", ErrBlockedAddress, addr.Unmap())
			}
		}
		return nil
	}
}

// CheckURL 对出站 URL 做语法层面的校验：仅 http/https、必须有主机名、不得带账号口令。
// 目标 IP 是否允许访问由 NewSafeClient 在拨号时判断。
func CheckURL(raw string) error {
	if raw == "" || len(raw) > 2048 {
		return errors.New("httpx: 地址为空或过长")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return errors.New("httpx: 地址包含空白字符")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("httpx: 地址格式不正确")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("httpx: 只允许 http 或 https 地址")
	}
	if u.Hostname() == "" {
		return errors.New("httpx: 地址缺少主机名")
	}
	if u.User != nil {
		return errors.New("httpx: 地址不得包含账号口令")
	}
	return nil
}

// ReadBody 读取响应体的前 limit 字节（超出部分丢弃），用于限制不可信服务器的响应大小。调用方仍需关闭 Body。
func ReadBody(resp *http.Response, limit int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

var (
	// 不可作为出站目标的 IPv4 网段。
	blockedV4 = mustPrefixes(
		"0.0.0.0/8",       // 「本网络」
		"10.0.0.0/8",      // 私网
		"100.64.0.0/10",   // 运营商级 NAT（CGNAT）
		"127.0.0.0/8",     // 回环
		"169.254.0.0/16",  // 链路本地（含云厂商元数据地址）
		"172.16.0.0/12",   // 私网
		"192.0.0.0/24",    // IETF 协议分配
		"192.0.2.0/24",    // 文档示例 TEST-NET-1
		"192.88.99.0/24",  // 6to4 中继任播（已废弃）
		"192.168.0.0/16",  // 私网
		"198.18.0.0/15",   // 基准测试
		"198.51.100.0/24", // 文档示例 TEST-NET-2
		"203.0.113.0/24",  // 文档示例 TEST-NET-3
		"224.0.0.0/4",     // 组播
		"240.0.0.0/4",     // 保留（含受限广播 255.255.255.255）
	)
	// IPv6 只放行全球单播 2000::/3，再剔除其中的特殊段。
	globalUnicastV6 = netip.MustParsePrefix("2000::/3")
	blockedV6       = mustPrefixes(
		"2001::/23",     // IETF 协议分配（含 Teredo 2001::/32、ORCHID 等）
		"2001:db8::/32", // 文档示例
		"3fff::/20",     // 文档示例（新）
	)
	// 内嵌 IPv4 的 IPv6 前缀：取出 IPv4 后按 IPv4 规则判断。
	nat64V6    = netip.MustParsePrefix("64:ff9b::/96") // NAT64 知名前缀，IPv4 在最后 4 字节
	v4CompatV6 = netip.MustParsePrefix("::/96")        // IPv4-compatible（已废弃），IPv4 在最后 4 字节
	sixToFour  = netip.MustParsePrefix("2002::/16")    // 6to4，IPv4 在第 3~6 字节
)

// IsPublicAddr 判断地址是否为可以对外访问的公网单播地址。
//
// 拒绝：未指定地址、回环、私网、链路本地、CGNAT、文档/基准测试网段、组播、保留段、广播、
// IPv6 的 ULA / 链路本地 / 站点本地 / 组播 / 文档段 / Teredo 等，以及带 zone 的地址。
// IPv4-mapped、IPv4-compatible、NAT64、6to4 这些「内嵌 IPv4」的 IPv6 地址，取出其中的 IPv4 再判断。
func IsPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return publicV4(addr)
	}
	b := addr.As16()
	switch {
	case nat64V6.Contains(addr), v4CompatV6.Contains(addr):
		return publicV4(netip.AddrFrom4([4]byte(b[12:16])))
	case sixToFour.Contains(addr):
		return publicV4(netip.AddrFrom4([4]byte(b[2:6])))
	}
	if !globalUnicastV6.Contains(addr) {
		return false
	}
	for _, p := range blockedV6 {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

func publicV4(addr netip.Addr) bool {
	for _, p := range blockedV4 {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}
