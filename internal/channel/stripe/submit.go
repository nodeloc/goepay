package stripe

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
)

// Submit 创建 Checkout Session 并返回跳转地址：
//
//	web / jump / 未指定 → 跳转到 Stripe 托管的收银页（PC 与手机通用）
//	scan / jsapi / app / applet → 不支持
//
// 幂等：以 Idempotency-Key = TradeNo 创建会话，同一订单重复下单会拿回同一个会话。
// Stripe 要求同一幂等键的请求参数与首次完全一致，因此请求参数**只由订单与通道参数决定**，
// 不包含任何随当前时间变化的字段——这也是不传 expires_at 的原因：会话默认 24 小时有效，
// 订单超时后由平台经 Close 主动让会话过期。
func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("stripe: 下单请求不完整")
	}
	switch req.Method {
	case channel.MethodWeb, channel.MethodJump, "":
	default:
		return nil, channel.ErrNotSupported
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	form, err := sessionParams(c, req)
	if err != nil {
		return nil, err
	}
	var s session
	if err := p.call(ctx, c, http.MethodPost, "/v1/checkout/sessions", form, req.Order.TradeNo, &s); err != nil {
		return nil, asChannelError("Stripe 下单失败：", err)
	}
	// 幂等重放拿回的可能是一个已经结束的会话。
	switch {
	case s.Status == "complete":
		return nil, channel.NewError("", "订单已支付，请勿重复付款")
	case s.Status == "expired" || s.URL == "":
		return nil, channel.NewError("", "支付会话已过期，请重新下单")
	}
	if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, channel.NewError("", "Stripe 下单失败：返回的支付链接不合法")
	}
	fx, err := c.quote(req.Order.Amount)
	if err != nil {
		return nil, err
	}
	return &channel.PayResult{Type: channel.ResultJump, URL: s.URL, APITradeNo: s.ID, FX: fx}, nil
}

// sessionParams 组装创建会话的表单参数。
func sessionParams(c *config, req *channel.PayRequest) (url.Values, error) {
	o := req.Order
	if o.TradeNo == "" {
		return nil, channel.NewError("", "订单号不能为空")
	}
	if req.ReturnURL == "" {
		return nil, channel.NewError("", "Stripe 支付需要同步跳转地址")
	}
	amount, err := c.toMinor(o.Amount)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("client_reference_id", o.TradeNo)
	form.Set("metadata[trade_no]", o.TradeNo)
	// PaymentIntent 上也带订单号：退款对账与「按订单号搜索」的查单兜底都依赖它。
	form.Set("payment_intent_data[metadata][trade_no]", o.TradeNo)
	// 付款成功与中途取消都回到平台的同步跳转页，由平台按订单的实际状态展示结果。
	form.Set("success_url", req.ReturnURL)
	form.Set("cancel_url", req.ReturnURL)
	form.Set("line_items[0][quantity]", "1")
	form.Set("line_items[0][price_data][currency]", c.currency)
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(amount, 10))
	form.Set("line_items[0][price_data][product_data][name]", productName(o))
	for i, m := range paymentMethods(c, req.Channel.PayType) {
		form.Set("payment_method_types["+strconv.Itoa(i)+"]", m)
		if m == "wechat_pay" {
			// 微信支付必须声明客户端类型；Checkout 页面只支持 web（展示二维码）。
			form.Set("payment_method_options[wechat_pay][client]", "web")
		}
	}
	return form, nil
}

// paymentMethods 决定收银页展示的支付方式。
//
// 买家在平台收银台已经选定支付宝 / 微信 / 银行卡时，只展示对应的一种；
// 支付方式为 stripe（聚合）时使用通道参数 payment_method_types，为空则不传，由 Stripe 后台的动态支付方式决定。
func paymentMethods(c *config, payType string) []string {
	switch payType {
	case "alipay":
		return []string{"alipay"}
	case "wxpay":
		return []string{"wechat_pay"}
	case "bank":
		return []string{"card"}
	}
	return c.methodTypes
}

// productName 处理商品名：为空时用订单号兜底，过长时截到 120 个字符。
func productName(o *channel.Order) string {
	name := strings.TrimSpace(o.Name)
	if name == "" {
		return o.TradeNo
	}
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120])
	}
	return name
}
