package wxpay

import (
	"context"
	"errors"
	"strconv"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Refund 申请退款（secapi/pay/refund，需要 API 证书），以 out_refund_no=RefundNo 幂等：
// 同一退款单号、相同参数重复请求不会重复退款。
//
// 微信的同步应答只表示「退款申请已受理」，资金实际退回由 RefundQuery 确认，因此受理成功返回处理中。
func (p *Plugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	if req.Amount <= 0 || req.Amount > req.Order.Amount {
		return nil, channel.NewError("", "退款金额不正确")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	params := c.trade("")
	if req.Order.APITradeNo != "" {
		params["transaction_id"] = req.Order.APITradeNo
	} else {
		params["out_trade_no"] = req.Order.TradeNo
	}
	params["out_refund_no"] = req.RefundNo
	params["total_fee"] = fen(req.Order.Amount)
	params["refund_fee"] = fen(req.Amount)
	params["refund_desc"] = chutil.TruncateBytes(req.Reason, 80)
	data, err := p.call(ctx, c, "/secapi/pay/refund", params, callOpt{cert: true})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && !ae.unknownOutcome() {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	return &channel.RefundResult{Status: channel.StatusProcessing, APIRefundNo: data["refund_id"]}, nil
}

// RefundQuery 查询退款（refundquery，按 out_refund_no）。
//
// 上游返回「退款单不存在」时判为失败并标记 NotFound：退款申请是同步受理的，查不到通常即未受理，
// 但刚发起的退款可能还没落库，交易核心在保护期内把它当作处理中（见 channel.RefundResult.NotFound）。
func (p *Plugin) RefundQuery(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	params := c.trade("")
	params["out_refund_no"] = req.RefundNo
	data, err := p.call(ctx, c, "/pay/refundquery", params, callOpt{})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Code == "REFUNDNOTEXIST" {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: ae.Error(), NotFound: true}, nil
		}
		return nil, err
	}
	// 一笔订单可有多笔退款，字段带 _$n 下标，找到本次退款单对应的那一组。
	count, _ := strconv.Atoi(data["refund_count"])
	if count <= 0 || count > 100 {
		count = 100
	}
	for i := 0; i < count; i++ {
		n := strconv.Itoa(i)
		no, ok := data["out_refund_no_"+n]
		if !ok {
			break
		}
		if no != req.RefundNo {
			continue
		}
		res := &channel.RefundResult{APIRefundNo: data["refund_id_"+n]}
		switch data["refund_status_"+n] {
		case "SUCCESS":
			res.Status = channel.StatusSuccess
		case "PROCESSING":
			res.Status = channel.StatusProcessing
		case "REFUNDCLOSE":
			res.Status, res.Msg = channel.StatusFailed, "退款已关闭"
		case "CHANGE":
			// 资金已从商户号扣出，只是没能退到买家银行卡：不能当作失败补偿，转人工在商户平台处理
			res.Status, res.Msg = channel.StatusAbnormal, "退款异常：退款到银行卡失败，需在微信商户平台手动处理"
		default:
			return nil, &chutil.NetError{Err: errors.New("微信支付返回了未知的退款状态")}
		}
		return res, nil
	}
	return nil, &chutil.NetError{Err: errors.New("微信支付退款查询结果中没有该退款单")}
}
