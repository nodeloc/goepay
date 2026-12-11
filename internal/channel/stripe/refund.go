package stripe

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// intentOf 取订单对应的 PaymentIntent 号：订单上保存的是会话号时先查会话换出。
// 查会话时的上游错误原样返回，由调用方决定如何归类。
func (p *Plugin) intentOf(ctx context.Context, c *config, o *channel.Order) (string, error) {
	switch {
	case o.APITradeNo == "":
		return "", channel.NewError("", "订单缺少 Stripe 支付单号，无法操作退款")
	case !strings.HasPrefix(o.APITradeNo, sessionPrefix):
		return o.APITradeNo, nil
	}
	s, err := p.getSession(ctx, c, o.APITradeNo)
	if err != nil {
		return "", err
	}
	if s.PaymentIntent == "" {
		return "", channel.NewError("", "该订单在 Stripe 尚未产生付款，无法操作退款")
	}
	return string(s.PaymentIntent), nil
}

// refundResult 把 Stripe 的退款状态映射为统一状态。
func refundResult(r *refund) (*channel.RefundResult, error) {
	res := &channel.RefundResult{APIRefundNo: r.ID}
	switch r.Status {
	case "succeeded":
		res.Status = channel.StatusSuccess
	case "pending", "requires_action":
		res.Status = channel.StatusProcessing
	case "failed", "canceled":
		res.Status = channel.StatusFailed
		res.Msg = "Stripe 退款失败"
		if r.Status == "canceled" {
			res.Msg = "Stripe 退款已取消"
		}
		if r.FailureReason != "" {
			res.Msg += "：" + r.FailureReason
		}
	default:
		return nil, &chutil.NetError{Err: errors.New("Stripe 返回了未知的退款状态")}
	}
	return res, nil
}

// Refund 原路退款（创建 Refund），以 Idempotency-Key = RefundNo 幂等：
// 同一退款单号、相同参数的重复请求不会重复退款。
//
// 整单退款（退款金额等于订单金额）时不传 amount，由 Stripe 退回实际收到的全部外币金额；
// 部分退款使用网关按下单时的外币报价折算好的 RefundRequest.ForeignAmount（各笔累计不超过实收），
// 旧订单没有外币报价时才按当前汇率换算。
//
// 平台退款单号写在 metadata.refund_no 里，RefundQuery 靠它定位退款。
func (p *Plugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	if req.Amount <= 0 || req.Amount > req.Order.Amount {
		return nil, channel.NewError("", "退款金额不正确")
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	if req.Amount != req.Order.Amount {
		amount, err := c.refundMinor(req)
		if err != nil {
			return nil, err
		}
		form.Set("amount", strconv.FormatInt(amount, 10))
	}
	intent, err := p.intentOf(ctx, c, req.Order)
	if err != nil {
		// 退款请求尚未发出：上游明确拒绝查会话时可以直接按失败处理。
		return nil, asChannelError("Stripe 查询支付会话失败：", err)
	}
	form.Set("payment_intent", intent)
	form.Set("reason", "requested_by_customer")
	form.Set("metadata[refund_no]", req.RefundNo)
	if reason := strings.TrimSpace(req.Reason); reason != "" {
		form.Set("metadata[reason]", chutil.TruncateBytes(reason, 450))
	}
	var r refund
	if err := p.call(ctx, c, http.MethodPost, "/v1/refunds", form, req.RefundNo, &r); err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	return refundResult(&r)
}

// RefundQuery 查询退款：列出该笔付款的全部退款，按 metadata.refund_no 定位本次退款。
//
// 列表里找不到时判为失败并标记 NotFound：退款申请是同步受理的，查不到通常即未受理，
// 交易核心在保护期内把 NotFound 当作处理中（见 channel.RefundResult.NotFound）。
// 接口本身报错（包括 4xx）一律视为结果未知，不会被映射成失败。
func (p *Plugin) RefundQuery(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	intent, err := p.intentOf(ctx, c, req.Order)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("payment_intent", intent)
	q.Set("limit", strconv.Itoa(listPageSize))
	for page := 0; page < listMaxPages; page++ {
		var l list[refund]
		if err := p.call(ctx, c, http.MethodGet, "/v1/refunds", q, "", &l); err != nil {
			return nil, err
		}
		for i := range l.Data {
			if l.Data[i].Metadata["refund_no"] == req.RefundNo {
				return refundResult(&l.Data[i])
			}
		}
		if !l.HasMore || len(l.Data) == 0 {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: "Stripe 未查询到该笔退款（退款请求未被受理）", NotFound: true}, nil
		}
		q.Set("starting_after", l.Data[len(l.Data)-1].ID)
	}
	return nil, &chutil.NetError{Err: errors.New("该笔付款的退款记录过多，未能定位本次退款")}
}

// refundMinor 决定部分退款的外币金额：优先使用网关按下单时的报价折算好的金额；
// 订单的外币报价与通道当前的结算货币不一致（下单后改过货币）时拒绝，避免按错误的货币退款。
func (c *config) refundMinor(req *channel.RefundRequest) (int64, error) {
	if fx := req.Order.FX; fx != nil {
		if !strings.EqualFold(fx.Currency, c.currency) {
			return 0, channel.NewError("", "订单下单时的结算货币（"+strings.ToUpper(fx.Currency)+"）与通道当前配置不一致，无法自动退款")
		}
		if req.ForeignAmount > 0 {
			if req.ForeignAmount > fx.Minor {
				return 0, channel.NewError("", "退款的外币金额超过订单实收")
			}
			return req.ForeignAmount, nil
		}
	}
	return c.toMinor(req.Amount)
}
