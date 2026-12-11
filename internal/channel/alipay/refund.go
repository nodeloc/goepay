package alipay

import (
	"context"
	"errors"

	"github.com/nodeloc/goepay/internal/channel"
)

// tradeRef 生成定位交易的参数：有支付宝交易号时优先用它，否则用平台订单号。
func tradeRef(o *channel.Order) map[string]any {
	if o.APITradeNo != "" {
		return map[string]any{"trade_no": o.APITradeNo}
	}
	return map[string]any{"out_trade_no": o.TradeNo}
}

// Refund 原路退款（alipay.trade.refund），以 out_request_no=RefundNo 幂等：
// 同一退款单号重复请求不会重复退款。
//
// 按官方约定，只有 fund_change=Y 才能确认本次退款成功；重复请求或资金未变动时返回 N，
// 此时返回「处理中」，由 RefundQuery 确认最终结果。
func (p *Plugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	if req.Amount <= 0 {
		return nil, channel.NewError("", "退款金额必须大于 0")
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	biz := tradeRef(req.Order)
	biz["refund_amount"] = req.Amount.String()
	biz["out_request_no"] = req.RefundNo
	if req.Reason != "" {
		biz["refund_reason"] = req.Reason
	}
	resp, err := p.execute(ctx, c, "alipay.trade.refund", biz, nil)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && !ae.unknownOutcome() {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	res := &channel.RefundResult{Status: channel.StatusProcessing, APIRefundNo: resp.str("trade_no")}
	if resp.str("fund_change") == "Y" {
		res.Status = channel.StatusSuccess
	}
	return res, nil
}

// RefundQuery 查询退款（alipay.trade.fastpay.refund.query）。
//
// 官方约定：返回 refund_status=REFUND_SUCCESS 表示退款成功；未返回该字段表示
// 「退款请求未收到或退款失败」，两者无法区分，返回失败并标记 NotFound。注意退款发起后 10 秒内查询可能查不到，
// 交易核心在保护期内把 NotFound 当作处理中（见 channel.RefundResult.NotFound）。
func (p *Plugin) RefundQuery(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	biz := tradeRef(req.Order)
	biz["out_request_no"] = req.RefundNo
	resp, err := p.execute(ctx, c, "alipay.trade.fastpay.refund.query", biz, nil)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.SubCode == "ACQ.TRADE_NOT_EXIST" {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: ae.Error(), NotFound: true}, nil
		}
		return nil, err
	}
	if resp.str("refund_status") == "REFUND_SUCCESS" {
		return &channel.RefundResult{Status: channel.StatusSuccess, APIRefundNo: resp.str("trade_no")}, nil
	}
	return &channel.RefundResult{Status: channel.StatusFailed, Msg: "支付宝未查询到该笔退款（退款请求未收到或退款失败）", NotFound: true}, nil
}
