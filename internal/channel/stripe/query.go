package stripe

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

const (
	sessionPrefix = "cs_" // Checkout Session id
	intentPrefix  = "pi_" // PaymentIntent id

	listPageSize = 100
	listMaxPages = 5 // 兜底翻页的上限，避免在大量会话中无止境地查找
)

// safeTradeNo 判断订单号能否安全地拼进搜索表达式：只允许字母、数字、下划线与连字符。
func safeTradeNo(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// Query 主动查单。未支付返回 (nil, nil)。
//
// 按 Order.APITradeNo 的形态分三条路径：
//
//	cs_…  网关保存了下单时返回的会话号：直接查 Checkout Session
//	pi_…  订单已有 PaymentIntent 号：直接查 PaymentIntent
//	其它  网关没有保存会话号时的无状态兜底：按 metadata 里的平台订单号搜索 PaymentIntent。
//	      搜索接口的索引有约一分钟的延迟，且个别地区的账户不可用，因此只作兜底。
func (p *Plugin) Query(ctx context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	if o == nil || o.TradeNo == "" {
		return nil, errors.New("stripe: 订单为空")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(o.APITradeNo, sessionPrefix):
		s, err := p.getSession(ctx, c, o.APITradeNo)
		if err != nil {
			return nil, asChannelError("Stripe 查单失败：", err)
		}
		if s.tradeNo() != o.TradeNo {
			return nil, errors.New("stripe: 会话对应的订单号与本订单不一致")
		}
		if s.PaymentStatus != "paid" {
			return nil, nil
		}
		p.warnAmount(c, o, s.AmountTotal)
		return paidFromSession(c, s)
	case strings.HasPrefix(o.APITradeNo, intentPrefix):
		var pi paymentIntent
		if err := p.call(ctx, c, http.MethodGet, "/v1/payment_intents/"+url.PathEscape(o.APITradeNo), nil, "", &pi); err != nil {
			return nil, asChannelError("Stripe 查单失败：", err)
		}
		if pi.Metadata["trade_no"] != o.TradeNo {
			return nil, errors.New("stripe: PaymentIntent 对应的订单号与本订单不一致")
		}
		return p.paidFromIntent(c, o, &pi)
	}
	if !safeTradeNo(o.TradeNo) {
		return nil, errors.New("stripe: 订单号含有不支持的字符，无法按订单号查单")
	}
	q := url.Values{}
	q.Set("query", "metadata['trade_no']:'"+o.TradeNo+"'")
	q.Set("limit", "10")
	var found list[paymentIntent]
	if err := p.call(ctx, c, http.MethodGet, "/v1/payment_intents/search", q, "", &found); err != nil {
		return nil, asChannelError("Stripe 查单失败：", err)
	}
	for i := range found.Data {
		pi := &found.Data[i]
		if pi.Metadata["trade_no"] == o.TradeNo && pi.Status == "succeeded" {
			return p.paidFromIntent(c, o, pi)
		}
	}
	return nil, nil
}

// paidFromIntent 从 PaymentIntent 提取支付结果；尚未成功返回 (nil, nil)。
func (p *Plugin) paidFromIntent(c *config, o *channel.Order, pi *paymentIntent) (*channel.PaidInfo, error) {
	if pi.Status != "succeeded" {
		return nil, nil
	}
	if err := c.checkCurrency(pi.Currency); err != nil {
		return nil, err
	}
	received := pi.AmountReceived
	if received == 0 {
		received = pi.Amount
	}
	p.warnAmount(c, o, received)
	info := &channel.PaidInfo{APITradeNo: pi.ID, Buyer: pi.ReceiptEmail}
	if amt, ok := c.toCNY(received); ok {
		info.Amount = amt
	}
	return info, nil
}

// warnAmount 在上游金额与按当前汇率换算出的订单金额不一致时记一条告警。
//
// 未设置汇率时金额会经 PaidInfo.Amount 回传，由网关严格核对；设置了汇率时无法回传，
// 而后台可能在下单之后调整过汇率，直接拒绝会误伤已经真实付款的订单，所以这里只告警不拦截。
func (p *Plugin) warnAmount(c *config, o *channel.Order, got int64) {
	if c.rate == 0 || o.Amount <= 0 {
		return
	}
	if want, err := c.toMinor(o.Amount); err != nil || want != got {
		p.deps.Logger.Warn("stripe: 上游实付金额与按当前汇率换算的订单金额不一致（汇率可能在下单后调整过）",
			"trade_no", o.TradeNo, "upstream_minor", got, "expected_minor", want)
	}
}

// Close 让未支付订单的 Checkout Session 过期。会话不存在或已过期视为成功；已支付返回错误。
//
// 会话号优先取 Order.APITradeNo（cs_ 开头）；网关没有保存时走无状态兜底：
// 列出订单创建之后仍处于 open 状态的会话，按 client_reference_id 找到本订单的那一个，
// 最多翻 5 页（每页 100 条），找不到视为无需关闭。
func (p *Plugin) Close(ctx context.Context, ch *channel.Channel, o *channel.Order) error {
	if o == nil || o.TradeNo == "" {
		return errors.New("stripe: 订单为空")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return err
	}
	id := o.APITradeNo
	if strings.HasPrefix(id, sessionPrefix) {
		s, err := p.getSession(ctx, c, id)
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.notFound() {
				return nil
			}
			return asChannelError("Stripe 关单失败：", err)
		}
		if s.tradeNo() != o.TradeNo {
			return errors.New("stripe: 会话对应的订单号与本订单不一致")
		}
		switch s.Status {
		case "expired":
			return nil
		case "complete":
			return channel.NewError("", "订单已支付，不能关闭")
		}
	} else {
		if id, err = p.findOpenSession(ctx, c, o); err != nil {
			return asChannelError("Stripe 关单失败：", err)
		}
		if id == "" {
			return nil
		}
	}
	if err := p.call(ctx, c, http.MethodPost, "/v1/checkout/sessions/"+url.PathEscape(id)+"/expire", nil, "", nil); err != nil {
		return asChannelError("Stripe 关单失败：", err)
	}
	return nil
}

// findOpenSession 在订单创建之后的 open 会话中查找本订单的会话号；找不到返回空字符串。
func (p *Plugin) findOpenSession(ctx context.Context, c *config, o *channel.Order) (string, error) {
	if o.CreatedAt.IsZero() {
		return "", nil
	}
	q := url.Values{}
	q.Set("status", "open")
	q.Set("limit", strconv.Itoa(listPageSize))
	// 留 5 分钟余量，容忍平台与上游之间的时钟偏差。
	q.Set("created[gte]", strconv.FormatInt(o.CreatedAt.Add(-5*time.Minute).Unix(), 10))
	for page := 0; page < listMaxPages; page++ {
		var l list[session]
		if err := p.call(ctx, c, http.MethodGet, "/v1/checkout/sessions", q, "", &l); err != nil {
			return "", err
		}
		for i := range l.Data {
			if l.Data[i].tradeNo() == o.TradeNo && l.Data[i].ID != "" {
				return l.Data[i].ID, nil
			}
		}
		if !l.HasMore || len(l.Data) == 0 {
			break
		}
		q.Set("starting_after", l.Data[len(l.Data)-1].ID)
	}
	return "", nil
}
