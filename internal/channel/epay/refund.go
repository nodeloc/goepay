package epay

import (
	"context"
	"errors"
	"net/url"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Refund 调用上游退款接口（api.php?act=refund）。
//
// 幂等性说明：V1 协议的退款接口只有「订单号 + 金额」，没有商户退款单号。
// 这里仍把 RefundNo 以 refund_no / out_refund_no 两个名字一并提交——支持的上游会据此去重，
// 不支持的上游会忽略它，此时重复请求可能造成重复退款。因此：
//   - 上游明确返回失败 → Failed；
//   - 网络超时等结果未知的情况返回 error，调用方**不要自动重试**，应人工到上游核实。
func (p *Plugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	if req.Amount <= 0 {
		return nil, channel.NewError("", "退款金额必须大于 0")
	}
	c, err := p.loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	form.Set("pid", c.pid)
	form.Set("key", c.key)
	if req.Order.APITradeNo != "" {
		form.Set("trade_no", req.Order.APITradeNo)
	} else {
		form.Set("out_trade_no", req.Order.TradeNo)
	}
	form.Set("money", req.Amount.String())
	form.Set("refund_no", req.RefundNo)
	form.Set("out_refund_no", req.RefundNo)
	_, r, err := p.request(ctx, c.apiURL+"api.php?act=refund", form)
	if err != nil {
		if errors.Is(err, errNotJSON) {
			return nil, &chutil.NetError{Err: errors.New("上游返回数据解析失败")}
		}
		return nil, err
	}
	if r.str("code") != "0" {
		return &channel.RefundResult{Status: channel.StatusFailed, Msg: chutil.FirstNonEmpty(r.str("msg"), "上游退款失败")}, nil
	}
	return &channel.RefundResult{Status: channel.StatusSuccess, APIRefundNo: r.str("refund_no"), Msg: r.str("msg")}, nil
}
