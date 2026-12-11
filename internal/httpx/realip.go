package httpx

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// RealIP 解析客户端真实 IP 并放入 context（ClientIP 读取）。
//
// 只有当直连对端（RemoteAddr）落在 trusted 网段内时才采信代理头：
//   - X-Forwarded-For：从右往左跳过可信代理，取第一个不可信地址（最右侧的不可信地址是可信代理亲眼所见，
//     左边的内容都可能由客户端伪造）；全部可信时取最左侧；
//   - 没有 X-Forwarded-For 时采信 X-Real-IP。
//
// 对端不可信（直接暴露在公网，或 trusted 为空）时一律使用 RemoteAddr，忽略全部代理头。
func RealIP(trusted []netip.Prefix) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := resolveClientIP(r, trusted)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxClientIP, ip)))
		})
	}
}

// ClientIP 返回客户端 IP 的文本形式：优先取 RealIP 中间件的结果，未挂中间件时回落到 RemoteAddr 的主机部分。
func ClientIP(r *http.Request) string {
	if ip, ok := r.Context().Value(ctxClientIP).(string); ok && ip != "" {
		return ip
	}
	return remoteHost(r.RemoteAddr)
}

// remoteHost 取 RemoteAddr 的主机部分并规整（IPv4-mapped IPv6 还原为 IPv4，去掉 zone）。
func remoteHost(remoteAddr string) string {
	if addr, ok := parseRemote(remoteAddr); ok {
		return addr.String()
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

func parseRemote(remoteAddr string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	return parseIP(remoteAddr)
}

func parseIP(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	// 兼容 "[::1]" 与 "[::1]:1234"、"1.2.3.4:1234" 这类带端口的写法
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

func isTrusted(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func resolveClientIP(r *http.Request, trusted []netip.Prefix) string {
	remote, ok := parseRemote(r.RemoteAddr)
	if !ok {
		return remoteHost(r.RemoteAddr)
	}
	if len(trusted) == 0 || !isTrusted(remote, trusted) {
		return remote.String()
	}

	// 多个 X-Forwarded-For 头按出现顺序拼接
	var hops []string
	for _, h := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(h, ",")...)
	}
	if len(hops) > 0 {
		client := remote
		for i := len(hops) - 1; i >= 0; i-- {
			addr, ok := parseIP(hops[i])
			if !ok {
				// 无法解析的一跳之左不再可信，停在已确认的最后一跳
				break
			}
			client = addr
			if !isTrusted(addr, trusted) {
				break
			}
		}
		return client.String()
	}
	if addr, ok := parseIP(r.Header.Get("X-Real-IP")); ok {
		return addr.String()
	}
	return remote.String()
}
