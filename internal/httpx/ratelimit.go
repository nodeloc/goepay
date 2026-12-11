package httpx

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/cache"
)

// RateLimitOptions 配置限流中间件。
type RateLimitOptions struct {
	Name       string                     // 限流域，用于区分不同接口的计数（如 "login"、"api"）
	Limit      int                        // 窗口内允许的次数；<=0 表示不限流
	Window     time.Duration              // 窗口长度
	Sliding    bool                       // true 用滑动窗口（精确），false 用固定窗口（开销最小）
	Key        func(*http.Request) string // 限流维度，默认按客户端来源（ClientKey：IPv4 地址 / IPv6 的 /64）；返回空串表示本次请求不限流
	FailClosed bool                       // Redis 故障时：false 放行（默认），true 返回 503
}

// RateLimit 基于 Redis 的限流中间件。超限返回 429 信封并带 Retry-After 头。
func RateLimit(c *cache.Cache, opts RateLimitOptions) func(http.Handler) http.Handler {
	keyFn := opts.Key
	if keyFn == nil {
		keyFn = ClientKey
	}
	if opts.Window <= 0 {
		opts.Window = time.Minute
	}
	return func(next http.Handler) http.Handler {
		if c == nil || opts.Limit <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			k := keyFn(r)
			if k == "" {
				next.ServeHTTP(w, r)
				return
			}
			key := "http:" + opts.Name + ":" + k
			var (
				res cache.RateResult
				err error
			)
			if opts.Sliding {
				res, err = c.AllowSliding(r.Context(), key, opts.Limit, opts.Window)
			} else {
				res, err = c.AllowFixed(r.Context(), key, opts.Limit, opts.Window)
			}
			if err != nil {
				if opts.FailClosed {
					writeEnvelope(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "服务暂不可用，请稍后再试")
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			if !res.Allowed {
				secs := int(math.Ceil(res.RetryAfter.Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				writeEnvelope(w, http.StatusTooManyRequests, http.StatusTooManyRequests, "请求过于频繁，请稍后再试")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ClientKey 返回按来源限流 / 计数时使用的标识：IPKey(ClientIP(r))。
func ClientKey(r *http.Request) string { return IPKey(ClientIP(r)) }

// IPKey 返回按来源限流 / 计数时使用的标识：IPv4 为地址本身；IPv6 按 /64 聚合
// （一台主机 / 一个家庭宽带通常分到整段 /64，按完整地址计数等于不限）。无法解析时原样返回。
func IPKey(ip string) string { return IPPrefix(ip, 64) }

// IPPrefix 返回 IPv6 地址所在的 /bits 网段（如 "2001:db8:1::/48"）；IPv4（含 IPv4-mapped）原样返回地址；
// 无法解析时原样返回输入。
func IPPrefix(ip string, bits int) string {
	addr, ok := parseIP(ip)
	if !ok {
		return ip
	}
	if addr.Is4() {
		return addr.String()
	}
	p, err := addr.Prefix(bits)
	if err != nil {
		return addr.String()
	}
	return p.String()
}

// IsIPv6 判断地址是否为（非 IPv4-mapped 的）IPv6 地址。
func IsIPv6(ip string) bool {
	addr, ok := parseIP(ip)
	return ok && addr.Is6()
}
