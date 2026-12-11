package wxpayn

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// refund 是退款申请与退款查询共用的应答。
type refund struct {
	RefundID    string `json:"refund_id"`
	OutRefundNo string `json:"out_refund_no"`
	Status      string `json:"status"`
}

// result 把微信的退款状态映射为统一状态。
func (r *refund) result() (*channel.RefundResult, error) {
	res := &channel.RefundResult{APIRefundNo: r.RefundID}
	switch r.Status {
	case "SUCCESS":
		res.Status = channel.StatusSuccess
	case "PROCESSING":
		res.Status = channel.StatusProcessing
	case "CLOSED":
		res.Status, res.Msg = channel.StatusFailed, "退款已关闭"
	case "ABNORMAL":
		// 资金已从商户号扣出，只是没能退到买家账户：不能当作失败补偿，转人工在商户平台处理
		res.Status, res.Msg = channel.StatusAbnormal, "退款异常：退回买家账户失败，需在微信商户平台手动处理"
	default:
		return nil, &chutil.NetError{Err: errors.New("微信支付返回了未知的退款状态")}
	}
	return res, nil
}

// Refund 申请退款（/v3/refund/domestic/refunds），以 out_refund_no=RefundNo 幂等：
// 同一退款单号、相同参数重复请求不会重复退款。APIv3 的退款不需要客户端证书。服务商模式下请求体带 sub_mchid。
//
// 同步应答多为 PROCESSING（已受理），资金实际退回由 RefundQuery 确认。
func (p *Plugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	if req.Amount <= 0 || req.Amount > req.Order.Amount {
		return nil, channel.NewError("", "退款金额不正确")
	}
	c, err := loadTradeConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	body := c.withSub(map[string]any{
		"out_refund_no": req.RefundNo,
		"amount":        map[string]any{"refund": fen(req.Amount), "total": fen(req.Order.Amount), "currency": "CNY"},
	})
	if req.Order.APITradeNo != "" {
		body["transaction_id"] = req.Order.APITradeNo
	} else {
		body["out_trade_no"] = req.Order.TradeNo
	}
	if reason := chutil.TruncateBytes(req.Reason, 80); reason != "" {
		body["reason"] = reason
	}
	var out refund
	if err := p.call(ctx, c, request{method: http.MethodPost, path: "/v3/refund/domestic/refunds", body: body}, &out); err != nil {
		if ae := definiteFailure(err); ae != nil {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	return out.result()
}

// RefundQuery 查询退款（按商户退款单号）。
//
// 上游返回「退款单不存在」时判为失败并标记 NotFound：退款申请是同步受理的，查不到通常即未受理，
// 但刚发起的退款可能还没落库，交易核心在保护期内把它当作处理中（见 channel.RefundResult.NotFound）。
func (p *Plugin) RefundQuery(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	c, err := loadTradeConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	var out refund
	err = p.call(ctx, c, request{
		method: http.MethodGet,
		path:   "/v3/refund/domestic/refunds/" + url.PathEscape(req.RefundNo),
		query:  c.subQuery(nil),
	}, &out)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.notFound() && !ae.unknownOutcome() {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: ae.Error(), NotFound: true}, nil
		}
		return nil, err
	}
	if out.OutRefundNo != "" && out.OutRefundNo != req.RefundNo {
		return nil, &chutil.NetError{Err: errors.New("微信支付退款查询结果与请求的退款单不一致")}
	}
	return out.result()
}
