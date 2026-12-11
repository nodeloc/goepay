package paypal

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Refund 原路退款（对扣款单发起退款），以 PayPal-Request-Id=RefundNo 幂等：
// 同一退款单号、相同参数重复请求不会重复退款，而是返回原退款单。
//
// 部分退款使用网关按下单时的外币报价折算好的金额（RefundRequest.ForeignAmount，各笔累计不超过实收），
// 旧订单没有外币报价时按通道当前汇率换算。整单退款（退款金额等于订单金额）时不传金额，
// 由 PayPal 退还扣款的全部剩余金额。
func (p *Plugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	return p.refund(ctx, req, false)
}

// RefundQuery 查询退款结果。
//
// PayPal 不支持按商户退款单号查询，这里用与 Refund 完全相同的 PayPal-Request-Id 与请求体重放退款请求：
// 上游对同一 Request-Id 幂等，返回原退款单的最新状态。它等价于「用原单号重试」——
// 若原请求当初没有到达上游，这次调用会真正发起退款，这正是处理中退款所期望的收敛方向。
//
// 重放时上游返回的任何错误都按「结果未知」处理，不会判为失败：只有退款单自身的状态是失败 / 已取消才算失败。
func (p *Plugin) RefundQuery(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	return p.refund(ctx, req, true)
}

func (p *Plugin) refund(ctx context.Context, req *channel.RefundRequest, replay bool) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	if req.Amount <= 0 || req.Amount > req.Order.Amount {
		return nil, channel.NewError("", "退款金额不正确")
	}
	if !validID(req.Order.APITradeNo) {
		return nil, channel.NewError("", "订单缺少 PayPal 扣款单号，无法退款")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"invoice_id": req.RefundNo}
	if req.Amount != req.Order.Amount {
		amount, err := c.refundAmount(req)
		if err != nil {
			return nil, err
		}
		body["amount"] = amount
	}
	if note := noteToPayer(req.Reason); note != "" {
		body["note_to_payer"] = note
	}
	var out struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	path := "/v2/payments/captures/" + url.PathEscape(req.Order.APITradeNo) + "/refund"
	if err := p.call(ctx, c, http.MethodPost, path, req.RefundNo, body, &out); err != nil {
		var ae *apiError
		if !errors.As(err, &ae) {
			return nil, err
		}
		if replay {
			return nil, &chutil.NetError{Err: errors.New("PayPal 退款查询未得到明确结果：" + ae.Error())}
		}
		return &channel.RefundResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
	}
	res := &channel.RefundResult{APIRefundNo: out.ID}
	switch out.Status {
	case "COMPLETED":
		res.Status = channel.StatusSuccess
	case "PENDING":
		res.Status = channel.StatusProcessing
	case "FAILED":
		res.Status, res.Msg = channel.StatusFailed, "PayPal 退款失败"
	case "CANCELLED":
		res.Status, res.Msg = channel.StatusFailed, "PayPal 退款已取消"
	default:
		return nil, &chutil.NetError{Err: errors.New("PayPal 返回了未知的退款状态")}
	}
	return res, nil
}

// noteToPayer 处理退款说明：PayPal 限制 255 个字符。
func noteToPayer(reason string) string {
	reason = strings.TrimSpace(reason)
	if r := []rune(reason); len(r) > 255 {
		reason = string(r[:255])
	}
	return reason
}
