package paypal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// config 是一次调用内解析出的通道参数，用完即弃。
type config struct {
	clientID  string
	secret    string
	apiBase   string
	currency  string
	decimals  int
	rate      chutil.Rate
	rateText  string // 通道参数 exchange_rate 原文（写进外币报价，仅供展示）
	webhookID string
}

func loadConfig(ch *channel.Channel) (*config, error) {
	if ch == nil {
		return nil, channel.NewError("", "通道参数缺失")
	}
	c := &config{
		clientID:  chutil.Cfg(ch, "client_id"),
		secret:    chutil.Cfg(ch, "client_secret"),
		currency:  strings.ToUpper(chutil.FirstNonEmpty(chutil.Cfg(ch, "currency"), "USD")),
		webhookID: chutil.Cfg(ch, "webhook_id"),
	}
	switch {
	case c.clientID == "":
		return nil, channel.NewError("", "Client ID 不能为空")
	case c.secret == "":
		return nil, channel.NewError("", "Client Secret 不能为空")
	}
	def := liveAPIBase
	switch chutil.Cfg(ch, "mode") {
	case "", "live":
	case "sandbox":
		def = sandboxAPIBase
	default:
		return nil, channel.NewError("", "运行环境只能是 live 或 sandbox")
	}
	base, err := chutil.BaseURL(chutil.Cfg(ch, "api_base"), def)
	if err != nil {
		return nil, err
	}
	c.apiBase = strings.TrimRight(base, "/")
	var ok bool
	if c.decimals, ok = currencyDecimals(c.currency); !ok {
		return nil, channel.NewError("", "不支持的收款货币")
	}
	if c.rate, err = chutil.ParseRate(chutil.Cfg(ch, "exchange_rate")); err != nil {
		return nil, channel.NewError("", err.Error())
	}
	c.rateText = strings.TrimSpace(chutil.Cfg(ch, "exchange_rate"))
	return c, nil
}

// tokenKey 是 access token 缓存的键：接口地址、Client ID 与 Client Secret 的摘要。
// 把 secret 纳入摘要是为了让「同一 Client ID 但密钥填错」的通道拿不到别的通道缓存的 token；缓存里不保存 secret 明文。
func (c *config) tokenKey() string {
	h := sha256.New()
	for _, s := range []string{c.apiBase, c.clientID, c.secret} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ---------------------------------------------------------------- 金额

// amountJSON 是 PayPal 的金额对象。
type amountJSON struct {
	CurrencyCode string `json:"currency_code"`
	Value        string `json:"value"`
}

// foreign 把人民币金额换算为收款货币的最小单位数量（外币 = 人民币 ÷ 汇率，四舍五入）。
func (c *config) foreign(a money.Amount) (int64, error) {
	minor, err := c.rate.ToForeign(a, c.decimals)
	if err != nil {
		return 0, channel.NewError("", "金额换算失败："+err.Error())
	}
	return minor, nil
}

// amountOf 生成下单 / 退款用的金额对象。
func (c *config) amountOf(a money.Amount) (*amountJSON, error) {
	minor, err := c.foreign(a)
	if err != nil {
		return nil, err
	}
	return &amountJSON{CurrencyCode: c.currency, Value: chutil.FormatMinor(minor, c.decimals)}, nil
}

// quote 生成下单时的外币报价（PayResult.FX）。
func (c *config) quote(a money.Amount) (*channel.FX, error) {
	minor, err := c.foreign(a)
	if err != nil {
		return nil, err
	}
	return &channel.FX{Currency: strings.ToLower(c.currency), Minor: minor, Rate: c.rateText}, nil
}

// orderQuote 给出本次下单使用的外币报价：订单已有报价（之前下过单）时原样沿用，没有才按通道当前的汇率换算。
// 已有报价的货币与通道当前的收款货币不一致（下单后改过货币）时拒绝：原来的 PayPal 订单是按旧货币创建的。
func (c *config) orderQuote(o *channel.Order) (*channel.FX, error) {
	if fx := o.FX; fx != nil && fx.Minor > 0 {
		if !strings.EqualFold(fx.Currency, c.currency) {
			return nil, channel.NewError("", "订单下单时的收款货币（"+strings.ToUpper(fx.Currency)+"）与通道当前配置不一致，请重新下单")
		}
		cp := *fx
		return &cp, nil
	}
	return c.quote(o.Amount)
}

// Quote 实现 channel.Quoter：网关在下单之前取得报价并保存，Submit 随后使用同一份报价。
func (p *Plugin) Quote(ch *channel.Channel, o *channel.Order) (*channel.FX, error) {
	if ch == nil || o == nil {
		return nil, errors.New("paypal: 报价请求不完整")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return nil, err
	}
	return c.orderQuote(o)
}

// refundAmount 生成部分退款的金额对象：优先使用网关按下单时的报价折算好的外币金额；
// 订单的外币报价与通道当前的收款货币不一致（下单后改过货币）时拒绝。
func (c *config) refundAmount(req *channel.RefundRequest) (*amountJSON, error) {
	if fx := req.Order.FX; fx != nil {
		if !strings.EqualFold(fx.Currency, c.currency) {
			return nil, channel.NewError("", "订单下单时的收款货币（"+strings.ToUpper(fx.Currency)+"）与通道当前配置不一致，无法自动退款")
		}
		if req.ForeignAmount > 0 {
			if req.ForeignAmount > fx.Minor {
				return nil, channel.NewError("", "退款的外币金额超过订单实收")
			}
			return &amountJSON{CurrencyCode: c.currency, Value: chutil.FormatMinor(req.ForeignAmount, c.decimals)}, nil
		}
	}
	return c.amountOf(req.Amount)
}

// cny 把上游实收的外币金额还原为人民币，供网关与订单金额核对；无法精确还原时返回 0（表示未提供）。
//
// 只有「未设置汇率且货币为两位小数」时数值才与订单金额逐分相等。设置了汇率、或货币没有小数位时，
// 换算存在舍入、不可逆，因此不回传金额——PayPal 订单金额是创建订单时由服务端写死的，买家无法改动，
// 扣款也只会按该金额全额执行。
func (c *config) cny(minor int64) money.Amount {
	if c.decimals != 2 {
		return 0
	}
	a, ok := c.rate.ToCNY(minor, c.decimals)
	if !ok {
		return 0
	}
	return a
}

// ---------------------------------------------------------------- access token

const (
	tokenSkew       = 60 * time.Second // 到期前这么久就视为过期，提前刷新
	maxTokenEntries = 256
)

// tokenCache 是 OAuth2 access token 的进程内短缓存，并发安全。
//
// 这是「插件无状态」约定下允许的上游凭证缓存：access token 由 PayPal 签发、数小时后自动失效，
// 缓存它只是为了不在每次接口调用前都多一次取 token 的往返。商户的 Client Secret 不在缓存中。
// 缓存挂在 Plugin 实例上而不是包级变量，进程重启或换实例即清空。
type tokenCache struct {
	mu    sync.Mutex
	items map[string]*tokenEntry
}

// tokenEntry 的 token / expire 由 tokenCache.mu 保护；fetch 是容量为 1 的信号量，
// 保证同一凭证同时只有一个取 token 的请求在途（等待方可随 ctx 取消）。
type tokenEntry struct {
	fetch  chan struct{}
	token  string
	expire time.Time
}

func newTokenCache() *tokenCache {
	return &tokenCache{items: map[string]*tokenEntry{}}
}

// get 返回仍然有效的 token；没有或即将过期时返回空串。
func (tc *tokenCache) get(key string, now time.Time) string {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if e := tc.items[key]; e != nil && e.token != "" && now.Before(e.expire.Add(-tokenSkew)) {
		return e.token
	}
	return ""
}

// entry 取（必要时创建）某个凭证的缓存条目。
func (tc *tokenCache) entry(key string, now time.Time) *tokenEntry {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	e := tc.items[key]
	if e == nil {
		if len(tc.items) >= maxTokenEntries {
			// 轮换过密钥的旧条目不会再被访问，条目过多时清掉已过期的。
			for k, old := range tc.items {
				if !now.Before(old.expire) {
					delete(tc.items, k)
				}
			}
		}
		e = &tokenEntry{fetch: make(chan struct{}, 1)}
		tc.items[key] = e
	}
	return e
}

func (tc *tokenCache) put(e *tokenEntry, token string, expire time.Time) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	e.token, e.expire = token, expire
}

// invalidate 作废指定的 token；缓存里已经是更新的 token 时不动它。
func (tc *tokenCache) invalidate(key, token string) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if e := tc.items[key]; e != nil && e.token == token {
		e.token = ""
	}
}

// accessToken 返回可用的 access token：优先取缓存，否则向 PayPal 申请。
func (p *Plugin) accessToken(ctx context.Context, c *config) (string, error) {
	key := c.tokenKey()
	if tok := p.tokens.get(key, p.deps.Now()); tok != "" {
		return tok, nil
	}
	e := p.tokens.entry(key, p.deps.Now())
	select {
	case e.fetch <- struct{}{}:
	case <-ctx.Done():
		return "", &chutil.NetError{Err: ctx.Err()}
	}
	defer func() { <-e.fetch }()
	// 排队期间别的请求可能已经取到了。
	if tok := p.tokens.get(key, p.deps.Now()); tok != "" {
		return tok, nil
	}
	tok, ttl, err := p.fetchToken(ctx, c)
	if err != nil {
		return "", err
	}
	p.tokens.put(e, tok, p.deps.Now().Add(ttl))
	return tok, nil
}

// fetchToken 以 client_credentials 方式申请 access token。
// 凭证错误返回 *channel.Error（请求未发出业务接口）；其它失败返回 *chutil.NetError。错误文本不含凭证。
func (p *Plugin) fetchToken(ctx context.Context, c *config) (string, time.Duration, error) {
	form := url.Values{"grant_type": {"client_credentials"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase+"/v1/oauth2/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, channel.NewError("", "接口地址不合法")
	}
	req.SetBasicAuth(c.clientID, c.secret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	status, body, err := chutil.Do(p.deps.HTTP, req)
	if err != nil {
		return "", 0, err
	}
	switch {
	case status == http.StatusOK:
	case status == http.StatusUnauthorized || status == http.StatusBadRequest:
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		return "", 0, channel.NewError(e.Error, "PayPal 凭证验证失败，请检查 Client ID、Client Secret 与运行环境")
	default:
		return "", 0, &chutil.NetError{Err: errors.New("PayPal 授权接口返回 HTTP " + strconv.Itoa(status))}
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" {
		return "", 0, &chutil.NetError{Err: errors.New("PayPal 授权接口返回数据解析失败")}
	}
	if out.ExpiresIn < 0 {
		out.ExpiresIn = 0
	}
	return out.AccessToken, time.Duration(out.ExpiresIn) * time.Second, nil
}

// ---------------------------------------------------------------- 接口调用

// apiError 是 PayPal 明确返回的业务错误（HTTP 4xx，报文为 PayPal 的错误格式）。
type apiError struct {
	Status int
	Name   string // 错误大类，如 UNPROCESSABLE_ENTITY
	Issue  string // 具体原因，如 ORDER_ALREADY_CAPTURED
	Msg    string
}

// code 返回最具体的错误码。
func (e *apiError) code() string { return chutil.FirstNonEmpty(e.Issue, e.Name) }

func (e *apiError) Error() string {
	return "[" + e.code() + "]" + chutil.FirstNonEmpty(e.Msg, "未知错误")
}

// asChannelError 转成可展示给商户的业务错误。
func asChannelError(prefix string, err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return channel.NewError(ae.code(), prefix+chutil.FirstNonEmpty(ae.Msg, "未知错误"))
	}
	return err
}

// parseAPIError 解析 4xx 应答。报文不是 PayPal 的错误格式（多半来自中间代理）时无法判断请求是否被受理，按结果未知处理。
func parseAPIError(status int, body []byte) error {
	var e struct {
		Name    string `json:"name"`
		Message string `json:"message"`
		Details []struct {
			Issue       string `json:"issue"`
			Description string `json:"description"`
		} `json:"details"`
	}
	if err := json.Unmarshal(body, &e); err != nil || (e.Name == "" && len(e.Details) == 0) {
		return &chutil.NetError{Err: errors.New("PayPal 接口返回 HTTP " + strconv.Itoa(status))}
	}
	ae := &apiError{Status: status, Name: e.Name, Msg: e.Message}
	if len(e.Details) > 0 {
		ae.Issue = e.Details[0].Issue
		ae.Msg = chutil.FirstNonEmpty(e.Details[0].Description, e.Message)
	}
	ae.Msg = chutil.TruncateBytes(ae.Msg, 200)
	return ae
}

// call 调用 PayPal REST 接口：取 token → 发送 → 按状态码归类结果。
//
//   - body 为 []byte 时原样发送（Webhook 验签需要保留事件原文），其它值按 JSON 序列化，nil 表示无请求体；
//   - requestID 非空时作为 PayPal-Request-Id 发送，PayPal 以它保证写操作幂等；
//   - 返回 *apiError 表示上游明确拒绝；*chutil.NetError 表示结果未知（网络错误、5xx、429、鉴权反复失败）；
//   - 401 说明缓存的 token 已被上游作废：清掉缓存、重新取 token 后重试一次。
func (p *Plugin) call(ctx context.Context, c *config, method, path, requestID string, body, out any) error {
	var payload []byte
	switch b := body.(type) {
	case nil:
	case []byte:
		payload = b
	default:
		var err error
		if payload, err = json.Marshal(b); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		token, err := p.accessToken(ctx, c)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, c.apiBase+path, bytes.NewReader(payload))
		if err != nil {
			return channel.NewError("", "接口地址不合法")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Prefer", "return=representation")
		}
		if requestID != "" {
			req.Header.Set("PayPal-Request-Id", requestID)
		}
		status, resp, err := chutil.Do(p.deps.HTTP, req)
		if err != nil {
			return err
		}
		switch {
		case status == http.StatusUnauthorized:
			p.tokens.invalidate(c.tokenKey(), token)
			if attempt == 0 {
				continue
			}
			return &chutil.NetError{Err: errors.New("PayPal 接口鉴权失败（HTTP 401）")}
		case status >= 200 && status < 300:
			if out == nil {
				return nil
			}
			if err := json.Unmarshal(resp, out); err != nil {
				return &chutil.NetError{Err: errors.New("PayPal 返回数据解析失败")}
			}
			return nil
		case status == http.StatusTooManyRequests || status >= 500:
			return &chutil.NetError{Err: errors.New("PayPal 接口返回 HTTP " + strconv.Itoa(status))}
		default:
			return parseAPIError(status, resp)
		}
	}
}

// ---------------------------------------------------------------- 订单与扣款

type linkJSON struct {
	Href string `json:"href"`
	Rel  string `json:"rel"`
}

// captureJSON 是一笔扣款（买家实际付款）。
type captureJSON struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	Amount     amountJSON `json:"amount"`
	CustomID   string     `json:"custom_id"`
	InvoiceID  string     `json:"invoice_id"`
	CreateTime string     `json:"create_time"`
	UpdateTime string     `json:"update_time"`
}

// orderJSON 是 PayPal 订单（只取用得到的字段）。
type orderJSON struct {
	ID     string     `json:"id"`
	Status string     `json:"status"`
	Links  []linkJSON `json:"links"`
	Payer  struct {
		EmailAddress string `json:"email_address"`
		PayerID      string `json:"payer_id"`
	} `json:"payer"`
	PaymentSource struct {
		PayPal struct {
			EmailAddress string `json:"email_address"`
			AccountID    string `json:"account_id"`
		} `json:"paypal"`
	} `json:"payment_source"`
	PurchaseUnits []struct {
		CustomID  string `json:"custom_id"`
		InvoiceID string `json:"invoice_id"`
		Payments  struct {
			Captures []captureJSON `json:"captures"`
		} `json:"payments"`
	} `json:"purchase_units"`
}

// validID 校验来自外部（回跳参数、Webhook、订单记录）的 PayPal 单号：只允许字母、数字与连字符，
// 防止被拼进接口路径后改变请求目标。
func validID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '-':
		default:
			return false
		}
	}
	return true
}

// captureOrder 对买家已确认的订单执行扣款，返回扣款后的订单。
// 以 "capture-"+订单号 作为 PayPal-Request-Id，回跳、Webhook、补单同时触发时不会重复扣款；
// 订单早已扣款（幂等记录过期后）时改为读取订单。
func (p *Plugin) captureOrder(ctx context.Context, c *config, orderID string) (*orderJSON, error) {
	var out orderJSON
	path := "/v2/checkout/orders/" + url.PathEscape(orderID)
	err := p.call(ctx, c, http.MethodPost, path+"/capture", "capture-"+orderID, struct{}{}, &out)
	if err == nil {
		return &out, nil
	}
	var ae *apiError
	if !errors.As(err, &ae) || ae.Issue != "ORDER_ALREADY_CAPTURED" {
		return nil, err
	}
	out = orderJSON{}
	if err := p.call(ctx, c, http.MethodGet, path, "", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// payment 是从上游报文里提取出的一笔已完成的付款。
type payment struct {
	tradeNo string // 平台订单号（下单时写入的 custom_id / invoice_id）
	minor   int64  // 实收外币金额（最小货币单位）
	info    *channel.PaidInfo
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// paidFromCapture 把一笔已完成的扣款转成支付结果；扣款货币必须与通道配置一致。
func (c *config) paidFromCapture(cp *captureJSON, buyer string) (*payment, error) {
	if cp.ID == "" {
		return nil, errors.New("paypal: 上游报文缺少扣款单号")
	}
	if cp.Amount.CurrencyCode != c.currency {
		return nil, errors.New("paypal: 上游扣款货币与通道配置的收款货币不一致")
	}
	minor, err := chutil.ParseMinor(cp.Amount.Value, c.decimals)
	if err != nil || minor <= 0 {
		return nil, errors.New("paypal: 上游返回的金额格式不正确")
	}
	return &payment{
		tradeNo: chutil.FirstNonEmpty(cp.CustomID, cp.InvoiceID),
		minor:   minor,
		info: &channel.PaidInfo{
			APITradeNo: cp.ID,
			Buyer:      buyer,
			Amount:     c.cny(minor),
			PaidAt:     parseTime(chutil.FirstNonEmpty(cp.UpdateTime, cp.CreateTime)),

			Currency:      strings.ToLower(cp.Amount.CurrencyCode),
			ForeignAmount: minor,
		},
	}, nil
}

// paidFromOrder 从订单里找出已完成的扣款。tradeNo 总是尽量返回；没有已完成的扣款时 pay 为 nil。
func (c *config) paidFromOrder(o *orderJSON) (tradeNo string, pay *payment, err error) {
	buyer := chutil.FirstNonEmpty(o.Payer.EmailAddress, o.PaymentSource.PayPal.EmailAddress,
		o.Payer.PayerID, o.PaymentSource.PayPal.AccountID)
	for i := range o.PurchaseUnits {
		pu := &o.PurchaseUnits[i]
		tradeNo = chutil.FirstNonEmpty(tradeNo, pu.CustomID, pu.InvoiceID)
		for j := range pu.Payments.Captures {
			cp := &pu.Payments.Captures[j]
			tradeNo = chutil.FirstNonEmpty(tradeNo, cp.CustomID, cp.InvoiceID)
			if cp.Status != "COMPLETED" || pay != nil {
				continue
			}
			if pay, err = c.paidFromCapture(cp, buyer); err != nil {
				return tradeNo, nil, err
			}
		}
	}
	if pay != nil {
		pay.tradeNo = tradeNo
	}
	return tradeNo, pay, nil
}
