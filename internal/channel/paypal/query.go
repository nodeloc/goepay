package paypal

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/nodeloc/goepay/internal/channel"
)

// Query 主动查单。未支付返回 (nil, nil)。
//
// PayPal 不能按商户订单号查询，只能用下单时返回的 PayPal 订单号（PayResult.APITradeNo，
// 由网关保存后经 Order.APITradeNo 传回）。网关没有保存该单号时无从查起，按未支付返回——
// 这种情况下支付结果仍可由买家回跳（Return）与 Webhook（Notify）送达。
//
//	订单 COMPLETED → 取已完成的扣款
//	订单 APPROVED  → 买家已确认但未扣款（付款后没有跳回），代为扣款
//	其它状态        → 未支付
//	订单不存在      → 订单支付成功后保存的上游单号是扣款单号，改按扣款单查询
func (p *Plugin) Query(ctx context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	if o == nil {
		return nil, errors.New("paypal: 订单为空")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return nil, err
	}
	if o.APITradeNo == "" {
		return nil, nil
	}
	if !validID(o.APITradeNo) {
		return nil, channel.NewError("", "PayPal查单失败：上游单号格式不正确")
	}
	var order orderJSON
	path := "/v2/checkout/orders/" + url.PathEscape(o.APITradeNo)
	if err := p.call(ctx, c, http.MethodGet, path, "", nil, &order); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			return p.queryCapture(ctx, c, o)
		}
		return nil, asChannelError("PayPal查单失败：", err)
	}
	switch order.Status {
	case "COMPLETED":
	case "APPROVED":
		captured, err := p.captureOrder(ctx, c, o.APITradeNo)
		if err != nil {
			return nil, asChannelError("PayPal扣款失败：", err)
		}
		order = *captured
	default:
		return nil, nil
	}
	_, pay, err := c.paidFromOrder(&order)
	if err != nil || pay == nil {
		return nil, err
	}
	return c.checked(pay, o)
}

// queryCapture 按扣款单号查询（订单已支付后 Order.APITradeNo 保存的是扣款单号）。
func (p *Plugin) queryCapture(ctx context.Context, c *config, o *channel.Order) (*channel.PaidInfo, error) {
	var cp captureJSON
	path := "/v2/payments/captures/" + url.PathEscape(o.APITradeNo)
	if err := p.call(ctx, c, http.MethodGet, path, "", nil, &cp); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, asChannelError("PayPal查单失败：", err)
	}
	if cp.Status != "COMPLETED" {
		return nil, nil
	}
	pay, err := c.paidFromCapture(&cp, "")
	if err != nil {
		return nil, err
	}
	return c.checked(pay, o)
}

// checked 确认查到的付款确实属于这笔平台订单。
//
// 未设置汇率时，下单金额完全由订单金额决定，这里顺带核对外币金额；设置了汇率则不核对——
// 汇率会被管理员不定期调整，下单与查单时的汇率可能不同，核对只会造成误报。
func (c *config) checked(pay *payment, o *channel.Order) (*channel.PaidInfo, error) {
	if pay.tradeNo != o.TradeNo {
		return nil, errors.New("paypal: 上游订单记录的商户订单号与平台订单不一致")
	}
	if c.rate == 0 {
		want, err := c.foreign(o.Amount)
		if err != nil {
			return nil, err
		}
		if want != pay.minor {
			return nil, errors.New("paypal: 上游实收金额与订单金额不一致")
		}
	}
	return pay.info, nil
}
