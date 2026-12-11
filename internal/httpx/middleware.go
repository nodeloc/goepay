// Package httpx 提供 HTTP 层的公共设施：中间件（请求号、panic 恢复、访问日志、安全头、请求体上限、
// 真实 IP、限流）、控制台 API 的 JSON 响应信封、分页/绑定/校验小工具，以及防 SSRF 的出站 HTTP 客户端。
//
// 中间件都是标准签名 func(http.Handler) http.Handler，可直接用于 chi 的 r.Use。推荐的挂载顺序：
//
//	r.Use(httpx.RequestID)
//	r.Use(httpx.RealIP(cfg.TrustedProxies))
//	r.Use(httpx.AccessLog(logger))
//	r.Use(httpx.Recover(logger))
//	r.Use(httpx.SecurityHeaders(httpx.SecurityOptions{HSTS: cfg.IsProd()}))
//	r.Use(httpx.BodyLimit(1 << 20))
//
// 安全约定：访问日志只记录路径，不记录查询串与请求体（其中可能带签名与商户密钥）；
// Fail 永远不会把内部错误文本返回给客户端。
package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/logctx"
)

type ctxKey int

const (
	ctxRequestID ctxKey = iota
	ctxClientIP
)

// HeaderRequestID 是请求号的头名称。
const HeaderRequestID = "X-Request-Id"

// respWriter 记录状态码与已写字节数，供访问日志与 panic 恢复使用。
type respWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
}

func wrapWriter(w http.ResponseWriter) *respWriter {
	if rw, ok := w.(*respWriter); ok {
		return rw
	}
	return &respWriter{ResponseWriter: w}
}

func (w *respWriter) WriteHeader(code int) {
	// 1xx 信息性响应不算最终状态（101 除外）
	if !w.wrote && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *respWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Flush 透传给底层（流式 CSV 导出等需要）。
func (w *respWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap 让 http.ResponseController 能找到底层 writer。
func (w *respWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ---------------------------------------------------------------- RequestID

func validRequestID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

// RequestID 读取或生成请求号：外部传入的 X-Request-Id 只接受不超过 64 位的 [A-Za-z0-9_-]，否则重新生成。
// 请求号写回响应头并放入 context（GetRequestID 读取；logctx 也会把它加到日志里）。
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(HeaderRequestID)
		if !validRequestID(id) {
			id = newRequestID()
		}
		w.Header().Set(HeaderRequestID, id)
		// 同时写入 logctx：service 层用 XxxContext(ctx, …) 记日志时自动带上 request_id
		ctx := logctx.WithRequestID(context.WithValue(r.Context(), ctxRequestID, id), id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// GetRequestID 返回 context 中的请求号；没有时返回空串。
func GetRequestID(ctx context.Context) string {
	id, _ := ctx.Value(ctxRequestID).(string)
	return id
}

// ---------------------------------------------------------------- Recover

// Recover 捕获 handler 的 panic：记录堆栈，尚未写出响应时返回 500 信封。
// http.ErrAbortHandler 按标准库约定继续上抛（用于主动中断连接）。
func Recover(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := wrapWriter(w)
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				logger.LogAttrs(r.Context(), slog.LevelError, "http panic",
					slog.String("panic", fmt.Sprint(rec)),
					slog.String("method", r.Method),
					slog.String("path", r.URL.Path),
					slog.String("request_id", GetRequestID(r.Context())),
					slog.String("stack", string(debug.Stack())),
				)
				if !rw.wrote {
					writeEnvelope(rw, http.StatusInternalServerError, http.StatusInternalServerError, msgInternal)
				}
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

// ---------------------------------------------------------------- AccessLog

const maxUALen = 200

// AccessLog 用 slog 记录每个请求：method、path、status、bytes、耗时、ip、request_id、ua。
// 只记录路径，不记录查询串与请求体（查询串里可能有签名与商户密钥）。健康检查（/healthz、/livez、/readyz）降为 debug 级别。
func AccessLog(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rw := wrapWriter(w)
			defer func() {
				status := rw.status
				if rec := recover(); rec != nil {
					// 外层没有 Recover 时也要留下日志，再继续上抛
					logAccess(logger, r, http.StatusInternalServerError, rw.bytes, time.Since(start))
					panic(rec)
				}
				if status == 0 {
					status = http.StatusOK
				}
				logAccess(logger, r, status, rw.bytes, time.Since(start))
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

func isProbePath(p string) bool { return p == "/healthz" || p == "/livez" || p == "/readyz" }

func logAccess(logger *slog.Logger, r *http.Request, status int, bytes int64, dur time.Duration) {
	level := slog.LevelInfo
	switch {
	case isProbePath(r.URL.Path) && status < 500:
		level = slog.LevelDebug
	case status >= 500:
		level = slog.LevelError
	}
	if !logger.Enabled(r.Context(), level) {
		return
	}
	ua := r.UserAgent()
	if len(ua) > maxUALen {
		ua = ua[:maxUALen]
	}
	logger.LogAttrs(r.Context(), level, "http",
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
		slog.Int("status", status),
		slog.Int64("bytes", bytes),
		slog.Float64("duration_ms", float64(dur.Microseconds())/1000),
		slog.String("ip", ClientIP(r)),
		slog.String("request_id", GetRequestID(r.Context())),
		slog.String("ua", ua),
	)
}

// ---------------------------------------------------------------- SecurityHeaders

// DefaultCSP 是默认的内容安全策略：只允许同源资源（样式允许内联，图片允许 data:），禁止被嵌入。
const DefaultCSP = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'"

// SecurityOptions 控制安全响应头。
type SecurityOptions struct {
	HSTS bool   // 仅生产环境（HTTPS）开启
	CSP  string // 为空使用 DefaultCSP
}

// SecurityHeaders 写入安全相关的响应头。头在调用 next 之前写入，handler 可以按需覆盖
// （例如支付页需要自动提交表单到上游时自行放宽 CSP）。
func SecurityHeaders(opts SecurityOptions) func(http.Handler) http.Handler {
	csp := opts.CSP
	if csp == "" {
		csp = DefaultCSP
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			h.Set("Content-Security-Policy", csp)
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), usb=(), interest-cohort=()")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			if opts.HSTS {
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ---------------------------------------------------------------- BodyLimit

// BodyLimit 限制请求体大小：Content-Length 已超限直接返回 413；否则用 http.MaxBytesReader 包住 Body，
// 读取超限时 handler 会得到 *http.MaxBytesError（Fail 会映射为 413）。
func BodyLimit(n int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if n > 0 {
				if r.ContentLength > n {
					writeEnvelope(w, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge, msgTooLarge)
					return
				}
				if r.Body != nil && r.Body != http.NoBody {
					r.Body = http.MaxBytesReader(w, r.Body, n)
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
