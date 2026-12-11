package httpx

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/metrics"
)

// ---------------------------------------------------------------- Deadline

// Deadline 给请求 ctx 设置处理截止时间：到点后数据库查询、上游调用、排队锁等都会随 ctx 取消，
// 不会因为某个依赖卡住而让请求与它占用的连接无限期挂着。不会主动写响应——handler 拿到 ctx 错误后按常规返回。
//
// pick 为每个请求选择截止时长（返回 0 表示不设）；为 nil 时一律用 d。
func Deadline(d time.Duration, pick func(r *http.Request) time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			timeout := d
			if pick != nil {
				timeout = pick(r)
			}
			if timeout <= 0 {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// ---------------------------------------------------------------- Metrics

var (
	mHTTPRequests = metrics.NewCounter("goepay_http_requests_total",
		"HTTP 请求数（route 为路由模板，不是原始路径）。", "method", "route", "status")
	mHTTPDuration = metrics.NewHistogram("goepay_http_request_duration_seconds",
		"HTTP 请求处理耗时（秒）。", nil, "method", "route")
)

var knownMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true, http.MethodOptions: true,
}

// Metrics 记录请求数与耗时，按 chi 的路由模板（如 /admin/api/orders/{trade_no}）聚合，不按原始路径，
// 避免订单号等进入标签造成指标爆炸。未匹配任何路由的请求记为 route="unmatched"。
// 必须挂在 chi 路由器上（r.Use），这样处理完成后能取到匹配的模板。
func Metrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := wrapWriter(w)
		defer func() {
			route := "unmatched"
			if rc := chi.RouteContext(r.Context()); rc != nil {
				if p := rc.RoutePattern(); p != "" {
					route = p
				}
			}
			method := r.Method
			if !knownMethods[method] {
				method = "OTHER"
			}
			status := rw.status
			if status == 0 {
				status = http.StatusOK
			}
			if rec := recover(); rec != nil {
				status = http.StatusInternalServerError
				defer panic(rec)
			}
			mHTTPRequests.Inc(method, route, strconv.Itoa(status))
			mHTTPDuration.Observe(time.Since(start).Seconds(), method, route)
		}()
		next.ServeHTTP(rw, r)
	})
}
