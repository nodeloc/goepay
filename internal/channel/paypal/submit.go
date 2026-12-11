package paypal

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
)

// Submit 创建 PayPal 订单并返回买家确认页的跳转地址。
//
// PayPal 只有「跳转到 PayPal 页面付款」一种场景，与设备无关：
//
//	web / jump / 未指定 → 跳转（ResultJump）
//	jsapi / app / scan / applet → ErrNotSupported
//
// 以 PayPal-Request-Id=TradeNo 幂等：同一平台订单重复提交拿回的是同一个 PayPal 订单。
// 为此请求体只由订单与通道参数决定，不包含任何随时间变化的字段。
// PayPal 订单号经 PayResult.APITradeNo 返回，网关应保存它供 Query 使用。
func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("paypal: 下单请求不完整")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	switch req.Method {
	case channel.MethodWeb, channel.MethodJump, "":
	default:
		return nil, channel.ErrNotSupported
	}
	if req.ReturnURL == "" {
		return nil, channel.NewError("", "PayPal 下单需要同步跳转地址")
	}
	o := req.Order
	amount, err := c.amountOf(o.Amount)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"intent": "CAPTURE",
		"purchase_units": []any{map[string]any{
			"amount":      amount,
			"description": description(o),
			"custom_id":   o.TradeNo,
			"invoice_id":  o.TradeNo,
		}},
		"payment_source": map[string]any{"paypal": map[string]any{
			"experience_context": map[string]string{
				"return_url":  req.ReturnURL,
				"cancel_url":  req.ReturnURL,
				"user_action": "PAY_NOW",
			},
		}},
	}
	var out orderJSON
	if err := p.call(ctx, c, http.MethodPost, "/v2/checkout/orders", o.TradeNo, body, &out); err != nil {
		return nil, asChannelError("PayPal下单失败：", err)
	}
	if out.Status == "COMPLETED" {
		return nil, channel.NewError("", "该订单已在 PayPal 完成支付，请勿重复付款")
	}
	link := approveLink(out.Links)
	if out.ID == "" || link == "" {
		return nil, channel.NewError("", "PayPal下单失败：未返回支付链接")
	}
	fx, err := c.quote(o.Amount)
	if err != nil {
		return nil, err
	}
	return &channel.PayResult{Type: channel.ResultJump, URL: link, APITradeNo: out.ID, FX: fx}, nil
}

// description 处理商品描述：PayPal 限制 127 个字符，为空时用订单号兜底。
func description(o *channel.Order) string {
	name := strings.TrimSpace(o.Name)
	if name == "" {
		return o.TradeNo
	}
	if r := []rune(name); len(r) > 127 {
		name = string(r[:127])
	}
	return name
}

// approveLink 取买家确认页地址：指定了 payment_source 时 rel 为 payer-action，否则为 approve。只接受 http(s) 链接。
func approveLink(links []linkJSON) string {
	for _, rel := range []string{"payer-action", "approve"} {
		for _, l := range links {
			if l.Rel != rel {
				continue
			}
			if u, err := url.Parse(l.Href); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
				return l.Href
			}
		}
	}
	return ""
}
