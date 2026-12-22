package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

const (
	defaultAPIBase  = "https://api.stripe.com"
	defaultCurrency = "cny"
)

// 货币按最小货币单位的表示方式分三类（以 Stripe 的约定为准）：
//
//	零小数货币    金额直接是整数货币单位：1230 日元传 1230；
//	整数单位货币  接口仍按两位小数表示，但小数部分必须是 00：5 冰岛克朗传 500；
//	三位小数货币  暂不支持，配置时直接报错；
//	其余          两位小数：12.30 美元传 1230。
var (
	zeroDecimalCurrencies = map[string]bool{
		"bif": true, "clp": true, "djf": true, "gnf": true, "jpy": true, "kmf": true, "krw": true, "mga": true,
		"pyg": true, "rwf": true, "vnd": true, "vuv": true, "xaf": true, "xof": true, "xpf": true,
	}
	wholeUnitCurrencies    = map[string]bool{"isk": true, "ugx": true}
	threeDecimalCurrencies = map[string]bool{"bhd": true, "jod": true, "kwd": true, "omr": true, "tnd": true}
)

// config 是一次调用内解析出的通道参数，用完即弃（插件不缓存密钥）。
type config struct {
	secretKey     string
	webhookSecret string
	currency      string      // 小写的三位货币代码
	decimals      int         // 换算时使用的小数位数：0 或 2
	unitMult      int64       // 整数单位货币为 100（换算出整数单位后再乘回两位小数表示），其余为 1
	methodTypes   []string    // 通道参数 payment_method_types，仅对支付方式 stripe 生效
	rate          chutil.Rate // 0 表示不换汇
	rateText      string      // 通道参数 exchange_rate 原文（写进外币报价，仅供展示）
	apiBase       string
}

// loadConfig 解析通道参数。needKey=false 时（验签 Webhook）不要求 secret_key，
// 这样 API 密钥配置有误也不影响接收通知。
func loadConfig(ch *channel.Channel, needKey bool) (*config, error) {
	if ch == nil {
		return nil, channel.NewError("", "通道参数缺失")
	}
	c := &config{
		secretKey:     chutil.Cfg(ch, "secret_key"),
		webhookSecret: chutil.Cfg(ch, "webhook_secret"),
		currency:      strings.ToLower(chutil.FirstNonEmpty(chutil.Cfg(ch, "currency"), defaultCurrency)),
		decimals:      2,
		unitMult:      1,
	}
	if needKey && c.secretKey == "" {
		return nil, channel.NewError("", "Stripe API 密钥不能为空")
	}
	if len(c.currency) != 3 || !isWord(c.currency, false) {
		return nil, channel.NewError("", "结算货币应为三位字母的货币代码")
	}
	switch {
	case threeDecimalCurrencies[c.currency]:
		return nil, channel.NewError("", "暂不支持三位小数的结算货币")
	case zeroDecimalCurrencies[c.currency]:
		c.decimals = 0
	case wholeUnitCurrencies[c.currency]:
		c.decimals, c.unitMult = 0, 100
	}
	rate, err := chutil.ParseRate(chutil.Cfg(ch, "exchange_rate"))
	if err != nil {
		return nil, channel.NewError("", err.Error())
	}
	c.rate, c.rateText = rate, strings.TrimSpace(chutil.Cfg(ch, "exchange_rate"))
	for _, m := range strings.Split(chutil.Cfg(ch, "payment_method_types"), ",") {
		if m = strings.TrimSpace(m); m == "" {
			continue
		}
		if !isWord(m, true) {
			return nil, channel.NewError("", "支付方式只能包含小写字母、数字与下划线，多个用逗号分隔")
		}
		if !contains(c.methodTypes, m) {
			c.methodTypes = append(c.methodTypes, m)
		}
	}
	base, err := chutil.BaseURL(chutil.Cfg(ch, "api_base"), defaultAPIBase)
	if err != nil {
		return nil, err
	}
	c.apiBase = strings.TrimRight(base, "/")
	return c, nil
}

// isWord 判断 s 是否只含小写字母（extended 为 true 时还允许数字与下划线）。
func isWord(s string, extended bool) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case extended && (r == '_' || (r >= '0' && r <= '9')):
		default:
			return false
		}
	}
	return true
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// toMinor 把人民币订单金额换算成上游接口使用的整数金额（通道货币的最小货币单位）。
// 金额换算只经 chutil.Rate 的定点运算，不经过浮点数。
func (c *config) toMinor(a money.Amount) (int64, error) {
	n, err := c.rate.ToForeign(a, c.decimals)
	if err != nil {
		return 0, channel.NewError("", "金额换算失败："+err.Error())
	}
	return n * c.unitMult, nil
}

// quote 生成下单时的外币报价（PayResult.FX）：Minor 是上游接口使用的整数金额（与 amount_total 同一表示）。
func (c *config) quote(a money.Amount) (*channel.FX, error) {
	minor, err := c.toMinor(a)
	if err != nil {
		return nil, err
	}
	return &channel.FX{Currency: c.currency, Minor: minor, Rate: c.rateText}, nil
}

// orderQuote 给出本次下单使用的外币报价：订单已有报价时原样沿用（Stripe 要求同一幂等键的参数不变，
// 且网关按已保存的报价核对实收），没有才按通道当前的汇率换算；下单后改过货币的拒绝。
func (c *config) orderQuote(o *channel.Order) (*channel.FX, error) {
	if fx := o.FX; fx != nil && fx.Minor > 0 {
		if !strings.EqualFold(fx.Currency, c.currency) {
			return nil, channel.NewError("", "订单下单时的结算货币（"+strings.ToUpper(fx.Currency)+"）与通道当前配置不一致，请重新下单")
		}
		cp := *fx
		return &cp, nil
	}
	return c.quote(o.Amount)
}

// Quote 实现 channel.Quoter：网关在下单之前取得报价并保存，Submit 随后使用同一份报价。
func (p *Plugin) Quote(ch *channel.Channel, o *channel.Order) (*channel.FX, error) {
	if ch == nil || o == nil {
		return nil, errors.New("stripe: 报价请求不完整")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return nil, err
	}
	return c.orderQuote(o)
}

// toCNY 把上游金额还原为人民币金额，用于让网关核对实付金额。
//
// 只有未设置汇率（数值 1:1）时才能精确还原；设置了汇率后换算存在舍入、不可逆，返回 ok=false，
// 不回传人民币金额。此时由外币金额（PaidInfo.ForeignAmount）与下单时记录的外币报价核对。
func (c *config) toCNY(minor int64) (money.Amount, bool) {
	if c.unitMult > 1 {
		if minor%c.unitMult != 0 {
			return 0, false
		}
		minor /= c.unitMult
	}
	return c.rate.ToCNY(minor, c.decimals)
}

// checkCurrency 确认上游对象的货币与通道配置一致。不一致通常意味着通道参数被改过或通知发错了通道，
// 此时金额没有可比性，必须拒绝。
func (c *config) checkCurrency(got string) error {
	if !strings.EqualFold(got, c.currency) {
		return errors.New("stripe: 上游货币与通道配置的结算货币不一致")
	}
	return nil
}

// apiError 是 Stripe 明确返回的失败（HTTP 4xx，且不属于限流 / 冲突 / 幂等键错误）：请求未被执行。
type apiError struct {
	Status int
	Type   string
	Code   string
	Msg    string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return "[" + e.Code + "]" + e.Msg
	}
	return e.Msg
}

// notFound 判断是否为「资源不存在」。
func (e *apiError) notFound() bool {
	return e.Status == http.StatusNotFound || e.Code == "resource_missing"
}

// asChannelError 转成可展示给商户的业务错误。
func asChannelError(prefix string, err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return channel.NewError(ae.Code, prefix+ae.Msg)
	}
	return err
}

// call 调用 Stripe 接口并把成功应答解析到 out。
//
// GET 请求的 params 放在查询串，POST 放在表单体（嵌套参数用方括号键名，如 metadata[trade_no]）。
// idemKey 非空时带上 Idempotency-Key 头：同一个键、相同参数的重复请求会得到第一次的结果。
//
// 错误分类：
//   - *apiError：上游明确拒绝，请求未被执行；
//   - *chutil.NetError：结果未知——网络错误、HTTP 5xx、429 限流、409 冲突（同一幂等键的请求仍在处理），
//     以及 idempotency_error（同一幂等键的参数与首次不一致，首次请求的结果无从得知）。
//
// 错误文本不含 API 密钥与请求地址。
func (p *Plugin) call(ctx context.Context, c *config, method, path string, params url.Values, idemKey string, out any) error {
	rawURL := c.apiBase + path
	var body io.Reader
	if method == http.MethodGet {
		if len(params) > 0 {
			rawURL += "?" + params.Encode()
		}
	} else {
		body = strings.NewReader(params.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return errors.New("stripe: 接口地址不合法")
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	status, data, err := chutil.Do(p.deps.HTTP, req)
	if err != nil {
		return err
	}
	if status >= 200 && status < 300 {
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				return &chutil.NetError{Err: errors.New("Stripe 返回数据解析失败")}
			}
		}
		return nil
	}
	var eb struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &eb)
	e := eb.Error
	switch {
	case status < 400 || status >= 500, status == http.StatusTooManyRequests, status == http.StatusConflict:
		return &chutil.NetError{Err: errors.New("Stripe 接口返回 HTTP " + strconv.Itoa(status))}
	case e.Type == "idempotency_error":
		return &chutil.NetError{Err: errors.New("Stripe 拒绝了请求：同一幂等键的请求参数与首次不一致，原请求结果未知")}
	}
	ae := &apiError{Status: status, Type: e.Type, Code: e.Code}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// 鉴权失败的原始提示会带出密钥片段，这里一律替换成固定文案。
		ae.Msg = "Stripe API 密钥无效或权限不足"
	case e.Message != "":
		ae.Msg = chutil.TruncateBytes(strings.ReplaceAll(e.Message, c.secretKey, "***"), 300)
	default:
		ae.Msg = "Stripe 接口返回 HTTP " + strconv.Itoa(status)
	}
	return ae
}

// ---------------------------------------------------------------- 上游对象

// ref 是对另一个对象的引用：Stripe 可能返回 id 字符串、展开后的对象或 null，这里统一取 id。
type ref string

func (r *ref) UnmarshalJSON(b []byte) error {
	*r = ""
	if string(b) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		*r = ref(s)
		return nil
	}
	var obj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return err
	}
	*r = ref(obj.ID)
	return nil
}

// session 是 Checkout Session 中本插件用到的字段。
type session struct {
	ID                string            `json:"id"`
	Mode              string            `json:"mode"`
	Status            string            `json:"status"`         // open / complete / expired
	PaymentStatus     string            `json:"payment_status"` // paid / unpaid / no_payment_required
	URL               string            `json:"url"`
	ClientReferenceID string            `json:"client_reference_id"`
	Metadata          map[string]string `json:"metadata"`
	AmountTotal       int64             `json:"amount_total"`
	Currency          string            `json:"currency"`
	PaymentIntent     ref               `json:"payment_intent"`
	CustomerDetails   *struct {
		Email string `json:"email"`
	} `json:"customer_details"`
}

// tradeNo 取会话对应的平台订单号：以下单时由服务端写入的 metadata.trade_no 为准。
// client_reference_id 可由买家在 Payment Link 的 URL 上自行指定，不能单独用来定位订单；
// 两者同时存在而不一致时视为不是本平台创建的会话，返回空串（忽略）。
func (s *session) tradeNo() string {
	no := s.Metadata["trade_no"]
	if s.ClientReferenceID != "" && s.ClientReferenceID != no {
		return ""
	}
	return no
}

// paymentIntent 是 PaymentIntent 中本插件用到的字段。
type paymentIntent struct {
	ID             string            `json:"id"`
	Status         string            `json:"status"`
	Amount         int64             `json:"amount"`
	AmountReceived int64             `json:"amount_received"`
	Currency       string            `json:"currency"`
	Metadata       map[string]string `json:"metadata"`
	ReceiptEmail   string            `json:"receipt_email"`
}

// refund 是 Refund 中本插件用到的字段。
type refund struct {
	ID            string            `json:"id"`
	Status        string            `json:"status"`
	FailureReason string            `json:"failure_reason"`
	Metadata      map[string]string `json:"metadata"`
}

// list 是列表 / 搜索接口的统一外层。
type list[T any] struct {
	Data    []T  `json:"data"`
	HasMore bool `json:"has_more"`
}

// getSession 按 id 取 Checkout Session。
func (p *Plugin) getSession(ctx context.Context, c *config, id string) (*session, error) {
	var s session
	if err := p.call(ctx, c, http.MethodGet, "/v1/checkout/sessions/"+url.PathEscape(id), nil, "", &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// paidFromSession 从已付款的会话提取支付结果。
func paidFromSession(c *config, s *session) (*channel.PaidInfo, error) {
	if err := c.checkCurrency(s.Currency); err != nil {
		return nil, err
	}
	info := &channel.PaidInfo{
		APITradeNo:    chutil.FirstNonEmpty(string(s.PaymentIntent), s.ID),
		Currency:      strings.ToLower(s.Currency),
		ForeignAmount: s.AmountTotal,
	}
	if s.CustomerDetails != nil {
		info.Buyer = s.CustomerDetails.Email
	}
	if amt, ok := c.toCNY(s.AmountTotal); ok {
		info.Amount = amt
	}
	return info, nil
}
