package goepay

import (
	"context"
	"crypto/rsa"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// NotifySuccess 是通知处理成功后应当原样输出的响应体。
const NotifySuccess = "success"

// 金额：元，字符串，最多两位小数。SDK 不做任何金额运算，只检查格式。
var moneyRe = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,2})?$`)

var pidRe = regexp.MustCompile(`^[0-9]+$`)

const (
	defaultTimeout = 10 * time.Second
	defaultMaxSkew = 300 * time.Second
	maxResponseLen = 4 << 20
)

// Config 是客户端配置。
type Config struct {
	BaseURL string // 接口根地址，例如 https://pay.example.com/
	PID     string // 商户 ID

	Key               string // 商户 MD5 密钥（V1 接口、V1 通知验签）
	PrivateKey        string // 商户 RSA 私钥：Base64(PKCS#8 DER) 或 PEM（V2 接口）
	PlatformPublicKey string // 平台公钥：Base64(X.509 DER) 或 PEM（V2 响应与通知验签）

	// Timeout 是单次请求的超时，默认 10 秒。提供了 HTTPClient 时以它自己的设置为准。
	Timeout time.Duration
	// HTTPClient 可选。默认的客户端带超时，并且不跟随重定向。
	HTTPClient *http.Client
	// ResponseMaxSkew 是 V2 响应时间戳允许的最大偏差，默认 300 秒；设为负数表示不检查。
	ResponseMaxSkew time.Duration
}

// Client 是 GoePay 商户接口客户端，可并发使用。
//
// 方法的参数与返回值都使用协议里的字段名（out_trade_no、notify_url……），SDK 负责补上 pid、timestamp、sign、sign_type，
// 并在 V2 接口成功时用平台公钥校验响应签名。
type Client struct {
	baseURL  string
	pid      string
	key      string
	priv     *rsa.PrivateKey
	platform *rsa.PublicKey
	http     *http.Client
	maxSkew  time.Duration
	now      func() time.Time
}

// New 创建客户端。密钥在这里解析：格式不对立刻报错，而不是等到第一笔通知进来。
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%w：BaseURL 必须是 http(s):// 开头的接口根地址", ErrConfig)
	}
	if !pidRe.MatchString(cfg.PID) {
		return nil, fmt.Errorf("%w：PID 必须是数字形式的商户 ID", ErrConfig)
	}
	c := &Client{baseURL: cfg.BaseURL, pid: cfg.PID, key: cfg.Key, http: cfg.HTTPClient, maxSkew: cfg.ResponseMaxSkew, now: time.Now}
	if !strings.HasSuffix(c.baseURL, "/") {
		c.baseURL += "/"
	}
	if cfg.PrivateKey != "" {
		if c.priv, err = ParsePrivateKey(cfg.PrivateKey); err != nil {
			return nil, fmt.Errorf("%w：%w", ErrConfig, err)
		}
	}
	if cfg.PlatformPublicKey != "" {
		if c.platform, err = ParsePublicKey(cfg.PlatformPublicKey); err != nil {
			return nil, fmt.Errorf("%w：%w", ErrConfig, err)
		}
	}
	if c.http == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		c.http = &http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if c.maxSkew == 0 {
		c.maxSkew = defaultMaxSkew
	}
	return c, nil
}

// String 不输出任何密钥，避免客户端被整个打进日志时泄露。
func (c Client) String() string {
	return fmt.Sprintf("goepay.Client{BaseURL: %q, PID: %q}", c.baseURL, c.pid)
}

// GoString 同 String（%#v 也不会输出密钥）。
func (c Client) GoString() string { return c.String() }

// ------------------------------------------------------------ 参数与签名

func clean(p Params) (Params, error) {
	out := make(Params, len(p)+4)
	for k, v := range p {
		if k == "sign" || k == "sign_type" || v == "" {
			continue
		}
		if k == "money" && !moneyRe.MatchString(v) {
			return nil, fmt.Errorf("%w：金额(money)的单位是元，最多两位小数，例如 \"1.00\"", ErrInvalidParam)
		}
		out[k] = v
	}
	return out, nil
}

func (c *Client) signV1(p Params) (Params, error) {
	if c.key == "" {
		return nil, fmt.Errorf("%w：V1 接口需要商户密钥（Key）", ErrConfig)
	}
	out, err := clean(p)
	if err != nil {
		return nil, err
	}
	out["pid"] = c.pid
	out["sign"] = MD5Sign(out, c.key)
	out["sign_type"] = "MD5"
	return out, nil
}

func (c *Client) signV2(p Params) (Params, error) {
	if c.priv == nil {
		return nil, fmt.Errorf("%w：V2 接口需要商户 RSA 私钥（PrivateKey）", ErrConfig)
	}
	out, err := clean(p)
	if err != nil {
		return nil, err
	}
	out["pid"] = c.pid
	out["timestamp"] = strconv.FormatInt(c.now().Unix(), 10)
	sig, err := RSASign(out, c.priv)
	if err != nil {
		return nil, err
	}
	out["sign"] = sig
	out["sign_type"] = "RSA"
	return out, nil
}

func values(p Params) url.Values {
	v := make(url.Values, len(p))
	for k, val := range p {
		v.Set(k, val)
	}
	return v
}

// ------------------------------------------------------------ HTTP

func (c *Client) post(ctx context.Context, path string, form Params, okCode int, signed bool) (Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, strings.NewReader(values(form).Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		// *url.Error 的文本包含请求地址；地址里只有 act，没有密钥
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseLen))
	if err != nil {
		return nil, err
	}
	res, signParams, err := ParseResponse(body)
	code, isInt := res.Int("code")
	if err != nil || !isInt {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, &ResponseError{HTTPStatus: resp.StatusCode, Body: snippet}
	}
	if code != int64(okCode) || resp.StatusCode < 200 || resp.StatusCode > 299 {
		ra, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return nil, &APIError{Code: int(code), Msg: res.Str("msg"), HTTPStatus: resp.StatusCode, RetryAfter: ra, Response: res}
	}
	if signed {
		if err := c.verifyResponse(signParams); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (c *Client) verifyResponse(p Params) error {
	if p["sign_type"] != "RSA" || !RSAVerify(p, c.platform) {
		return ErrSignature
	}
	if c.maxSkew > 0 {
		ts, err := strconv.ParseInt(p["timestamp"], 10, 64)
		if err != nil {
			return fmt.Errorf("%w：响应缺少时间戳", ErrSignature)
		}
		if d := c.now().Sub(time.Unix(ts, 0)); d > c.maxSkew || d < -c.maxSkew {
			return fmt.Errorf("%w：响应的时间戳超出允许范围", ErrSignature)
		}
	}
	return nil
}

func (c *Client) v2(ctx context.Context, path string, p Params) (Result, error) {
	if c.platform == nil {
		return nil, fmt.Errorf("%w：V2 接口需要平台公钥（PlatformPublicKey）来校验响应", ErrConfig)
	}
	form, err := c.signV2(p)
	if err != nil {
		return nil, err
	}
	return c.post(ctx, path, form, 0, true)
}

func (c *Client) v1API(ctx context.Context, act string, p Params, okCode int) (Result, error) {
	if c.key == "" {
		return nil, fmt.Errorf("%w：V1 接口需要商户密钥（Key）", ErrConfig)
	}
	form, err := clean(p)
	if err != nil {
		return nil, err
	}
	// 密钥放在请求体里，不出现在地址（访问日志）中
	form["pid"], form["key"] = c.pid, c.key
	return c.post(ctx, "api.php?act="+act, form, okCode, false)
}

// ------------------------------------------------------------ V1（MD5）

// V1SubmitEndpoint 是 V1 页面跳转支付的提交地址。
func (c *Client) V1SubmitEndpoint() string { return c.baseURL + "submit.php" }

// V1SubmitParams 返回页面跳转支付的表单参数（已签名）。把它们作为隐藏字段 POST 到 V1SubmitEndpoint。
func (c *Client) V1SubmitParams(order Params) (Params, error) { return c.signV1(order) }

// V1SubmitURL 返回页面跳转支付的完整地址（GET 跳转用）。
func (c *Client) V1SubmitURL(order Params) (string, error) {
	p, err := c.signV1(order)
	if err != nil {
		return "", err
	}
	return c.V1SubmitEndpoint() + "?" + values(p).Encode(), nil
}

// V1Create 调用 mapi.php 下单。返回 trade_no 以及 payurl / qrcode / urlscheme 三者之一。
func (c *Client) V1Create(ctx context.Context, order Params) (Result, error) {
	form, err := c.signV1(order)
	if err != nil {
		return nil, err
	}
	return c.post(ctx, "mapi.php", form, 1, false)
}

// V1MerchantInfo 查询商户信息（api.php?act=query）。
func (c *Client) V1MerchantInfo(ctx context.Context) (Result, error) {
	return c.v1API(ctx, "query", nil, 1)
}

// V1Settlements 查询结算记录（act=settle）。可选 limit、page 或 offset。没有记录时平台返回失败码。
func (c *Client) V1Settlements(ctx context.Context, p Params) (Result, error) {
	return c.v1API(ctx, "settle", p, 1)
}

// V1QueryOrder 查询单个订单（act=order）。传 trade_no 或 out_trade_no。
func (c *Client) V1QueryOrder(ctx context.Context, p Params) (Result, error) {
	return c.v1API(ctx, "order", p, 1)
}

// V1Orders 批量查询订单（act=orders）。可选 limit（最大 50）、page。
func (c *Client) V1Orders(ctx context.Context, p Params) (Result, error) {
	return c.v1API(ctx, "orders", p, 1)
}

// V1Refund 订单退款（act=refund）。传 trade_no 或 out_trade_no，以及 money。
// 这个接口的成功码是 0，SDK 已处理。它没有退款单号，不能安全重试。
func (c *Client) V1Refund(ctx context.Context, p Params) (Result, error) {
	return c.v1API(ctx, "refund", p, 0)
}

// ------------------------------------------------------------ V2（RSA）

// SubmitEndpoint 是 V2 页面跳转支付的提交地址。
func (c *Client) SubmitEndpoint() string { return c.baseURL + "api/pay/submit" }

// SubmitParams 返回页面跳转支付的表单参数（已签名，含 timestamp；请在生成后 5 分钟内提交）。
func (c *Client) SubmitParams(order Params) (Params, error) { return c.signV2(order) }

// SubmitURL 返回页面跳转支付的完整地址（GET 跳转用）。
func (c *Client) SubmitURL(order Params) (string, error) {
	p, err := c.signV2(order)
	if err != nil {
		return "", err
	}
	return c.SubmitEndpoint() + "?" + values(p).Encode(), nil
}

// Create 统一下单。返回 trade_no、pay_type、pay_info。
func (c *Client) Create(ctx context.Context, order Params) (Result, error) {
	return c.v2(ctx, "api/pay/create", order)
}

// Query 订单查询。传 trade_no 或 out_trade_no。
func (c *Client) Query(ctx context.Context, p Params) (Result, error) {
	return c.v2(ctx, "api/pay/query", p)
}

// Refund 订单退款。传 trade_no 或 out_trade_no、money，建议带 out_refund_no（幂等键）。
func (c *Client) Refund(ctx context.Context, p Params) (Result, error) {
	return c.v2(ctx, "api/pay/refund", p)
}

// RefundQuery 退款查询。传 refund_no 或 out_refund_no。status 为 1 才是退款成功。
func (c *Client) RefundQuery(ctx context.Context, p Params) (Result, error) {
	return c.v2(ctx, "api/pay/refundquery", p)
}

// Close 关闭未支付的订单。传 trade_no 或 out_trade_no。
func (c *Client) Close(ctx context.Context, p Params) (Result, error) {
	return c.v2(ctx, "api/pay/close", p)
}

// MerchantInfo 查询商户信息。
func (c *Client) MerchantInfo(ctx context.Context) (Result, error) {
	return c.v2(ctx, "api/merchant/info", nil)
}

// MerchantOrders 查询订单列表。可选 offset、limit（最大 50）、status。
func (c *Client) MerchantOrders(ctx context.Context, p Params) (Result, error) {
	return c.v2(ctx, "api/merchant/orders", p)
}

// TransferSubmit 发起代付。type、account、money 必填，建议带 out_biz_no（幂等键）。
// 返回的 status 为 0 表示处理中，不是失败。
func (c *Client) TransferSubmit(ctx context.Context, p Params) (Result, error) {
	return c.v2(ctx, "api/transfer/submit", p)
}

// TransferQuery 查询代付。传 biz_no 或 out_biz_no。
func (c *Client) TransferQuery(ctx context.Context, p Params) (Result, error) {
	return c.v2(ctx, "api/transfer/query", p)
}

// TransferBalance 查询可用于代付的余额。
func (c *Client) TransferBalance(ctx context.Context) (Result, error) {
	return c.v2(ctx, "api/transfer/balance", nil)
}

// ------------------------------------------------------------ 通知

// VerifyNotify 校验支付结果通知（异步通知与同步跳转通用）。
//
// 传入收到的全部查询参数：goepay.ParamsFromValues(r.URL.Query())。按 sign_type 选择算法：RSA 用平台公钥，
// MD5 用商户密钥；没有配置对应密钥、sign_type 不认识、签名不对都返回 false。
// 通知里的 pid 必须是本商户：平台的 RSA 密钥是所有商户共用的，别的商户收到的真实通知签名同样有效，
// 不核对 pid 就会把别人的付款当成自己订单的付款。
//
// 验签通过后仍需判断 trade_status == "TRADE_SUCCESS" 并核对订单金额。
func (c *Client) VerifyNotify(p Params) bool {
	if p["pid"] != c.pid {
		return false
	}
	switch p["sign_type"] {
	case "RSA":
		return c.platform != nil && RSAVerify(p, c.platform)
	case "MD5":
		return c.key != "" && MD5Verify(p, c.key)
	}
	return false
}
