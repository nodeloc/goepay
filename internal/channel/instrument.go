package channel

import (
	"net/http"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/metrics"
)

var (
	mUpstreamDuration = metrics.NewHistogram("goepay_upstream_request_duration_seconds",
		"通道插件请求上游（支付机构）的耗时（秒），按插件。", nil, "plugin")
	mUpstreamErrors = metrics.NewCounter("goepay_upstream_errors_total",
		"通道插件请求上游失败的次数（kind: network 网络错误或超时 / http5xx 上游 5xx），按插件。", "plugin", "kind")
	mUpstreamRequests = metrics.NewCounter("goepay_upstream_requests_total",
		"通道插件请求上游的次数，按插件与 HTTP 状态码类别（2xx / 4xx / 5xx / error）。", "plugin", "code")
)

// WithMetrics 返回一个共享底层连接、但会按插件名记录耗时与错误的 HTTP 客户端（插件注册时为每个插件各包一层）。
// 只记录插件名与状态码类别，不记录 URL、参数等可能含商户信息的内容。
func (d Deps) WithMetrics(plugin string) Deps {
	d = d.WithDefaults()
	c := *d.HTTP
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = &meteredTransport{base: base, plugin: plugin}
	d.HTTP = &c
	return d
}

type meteredTransport struct {
	base   http.RoundTripper
	plugin string
}

func (t *meteredTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t0 := time.Now()
	resp, err := t.base.RoundTrip(r)
	mUpstreamDuration.ObserveSince(t0, t.plugin)
	switch {
	case err != nil:
		mUpstreamErrors.Inc(t.plugin, "network")
		mUpstreamRequests.Inc(t.plugin, "error")
	default:
		class := strconv.Itoa(resp.StatusCode/100) + "xx"
		if resp.StatusCode >= 500 {
			mUpstreamErrors.Inc(t.plugin, "http5xx")
		}
		mUpstreamRequests.Inc(t.plugin, class)
	}
	return resp, err
}

// TransportWrapper 由包装 http.RoundTripper 的中间层（如指标埋点）实现：需要改动底层 *http.Transport 的代码
// （例如 chutil.ClientWithCert 附加客户端证书）可以先拆开、改完底层后再按原样包回去，而不是因为类型不符而失败。
type TransportWrapper interface {
	// Unwrap 返回被包装的下一层。
	Unwrap() http.RoundTripper
	// Rewrap 用同样的包装（同样的插件名等）包住 inner，返回新的一层；不修改接收者。
	Rewrap(inner http.RoundTripper) http.RoundTripper
}

// Unwrap 见 TransportWrapper。
func (t *meteredTransport) Unwrap() http.RoundTripper { return t.base }

// Rewrap 见 TransportWrapper。
func (t *meteredTransport) Rewrap(inner http.RoundTripper) http.RoundTripper {
	return &meteredTransport{base: inner, plugin: t.plugin}
}

// CloseIdleConnections 透传，让 http.Client.CloseIdleConnections 对包装后的客户端仍然有效。
func (t *meteredTransport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
