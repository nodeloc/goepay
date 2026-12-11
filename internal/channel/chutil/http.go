package chutil

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
)

// MaxBodySize 是读取上游响应体的上限（1MB）。
const MaxBodySize = 1 << 20

// NetError 表示「请求可能已到达上游、但结果未知」的网络层错误（超时、连接中断、响应无法读取等）。
//
// 它刻意不携带请求 URL：易支付查单、微信 OAuth 等接口会把密钥放在 query 里，
// 标准库 *url.Error 的文本包含完整 URL，直接向上抛会把密钥带进日志。
type NetError struct {
	Err error
}

func (e *NetError) Error() string {
	if e.Timeout() {
		return "请求上游超时"
	}
	return "请求上游失败: " + e.Err.Error()
}

func (e *NetError) Unwrap() error { return e.Err }

// Timeout 判断是否为超时。
func (e *NetError) Timeout() bool {
	if errors.Is(e.Err, context.DeadlineExceeded) {
		return true
	}
	var t interface{ Timeout() bool }
	return errors.As(e.Err, &t) && t.Timeout()
}

// IsUnknownOutcome 判断 err 是否属于「结果未知」的网络错误。
func IsUnknownOutcome(err error) bool {
	var ne *NetError
	return errors.As(err, &ne)
}

// Response 是 DoFull 返回的完整应答。
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// DoFull 与 Do 相同，但额外返回应答头（微信支付 APIv3 等把签名放在应答头里的上游需要）。
func DoFull(client *http.Client, req *http.Request) (*Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, &NetError{Err: err}
	}
	defer resp.Body.Close()
	out := &Response{Status: resp.StatusCode, Header: resp.Header}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBodySize+1))
	if err != nil {
		return out, &NetError{Err: err}
	}
	if len(body) > MaxBodySize {
		return out, &NetError{Err: errors.New("响应体超过 1MB 上限")}
	}
	out.Body = body
	return out, nil
}

// Do 执行请求并读取响应体（最多 MaxBodySize）。req 必须已绑定 context。
// 返回的错误已去除 URL。
func Do(client *http.Client, req *http.Request) (status int, body []byte, err error) {
	resp, err := DoFull(client, req)
	if resp != nil {
		status, body = resp.Status, resp.Body
	}
	return status, body, err
}

// Post 发送带 context 的 POST 请求。
func Post(ctx context.Context, client *http.Client, rawURL, contentType string, payload []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, errors.New("上游接口地址不合法")
	}
	req.Header.Set("Content-Type", contentType)
	return Do(client, req)
}

// PostForm 以 application/x-www-form-urlencoded 发送表单。
func PostForm(ctx context.Context, client *http.Client, rawURL string, form url.Values) (int, []byte, error) {
	return Post(ctx, client, rawURL, "application/x-www-form-urlencoded;charset=utf-8", []byte(form.Encode()))
}

// Get 发送带 context 的 GET 请求。
func Get(ctx context.Context, client *http.Client, rawURL string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, errors.New("上游接口地址不合法")
	}
	return Do(client, req)
}

// ClientWithCert 以 base 为模板构造带客户端证书的 http.Client，用于要求双向 TLS 的资金类接口。
//
// base 的超时、跳转策略、Transport 上的代理与根证书设置都会保留；为了不让证书私钥随连接池长期驻留
// （插件不得缓存密钥），返回的客户端禁用长连接，调用方用完后应调用 closeIdle。
// certPEM / keyPEM 为证书与私钥的 PEM 文本；格式错误时返回可展示的业务错误（不含证书内容）。
func ClientWithCert(base *http.Client, certPEM, keyPEM string) (client *http.Client, closeIdle func(), err error) {
	certPEM, keyPEM = normalizePEM(certPEM), normalizePEM(keyPEM)
	if certPEM == "" || keyPEM == "" {
		return nil, nil, channel.NewError("", "未配置商户证书与证书私钥")
	}
	pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		return nil, nil, channel.NewError("", "商户证书或证书私钥格式不正确，或两者不匹配")
	}
	if base == nil {
		base = http.DefaultClient
	}
	// 拆开指标埋点等包装层，在最底层的 *http.Transport 上附加证书，再按原顺序包回去
	var wrappers []channel.TransportWrapper
	rt := base.Transport
	for {
		w, ok := rt.(channel.TransportWrapper)
		if !ok {
			break
		}
		wrappers = append(wrappers, w)
		rt = w.Unwrap()
	}
	var tr *http.Transport
	switch t := rt.(type) {
	case nil:
		tr = http.DefaultTransport.(*http.Transport).Clone()
	case *http.Transport:
		tr = t.Clone()
	default:
		return nil, nil, errors.New("chutil: 当前 HTTP 客户端的 Transport 不支持附加客户端证书")
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	}
	tr.TLSClientConfig.Certificates = []tls.Certificate{pair}
	tr.DisableKeepAlives = true
	var out http.RoundTripper = tr
	for i := len(wrappers) - 1; i >= 0; i-- {
		out = wrappers[i].Rewrap(out)
	}
	c := *base
	c.Transport = out
	return &c, tr.CloseIdleConnections, nil
}

// normalizePEM 统一换行并去除首尾空白（后台 textarea 粘贴的内容常带 CRLF）。
func normalizePEM(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}
