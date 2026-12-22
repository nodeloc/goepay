package epay

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Refund 调用上游退款接口（api.php?act=refund）。
//
// 幂等性说明：V1 协议的退款接口只有「订单号 + 金额」，没有商户退款单号。
// 这里仍把 RefundNo 以 refund_no / out_refund_no 两个名字一并提交——支持的上游会据此去重，
// 不支持的上游会忽略它，此时重复请求可能造成重复退款。因此：
//   - 协议里约定的失败码（-1 ~ -5）→ Failed；
//   - code 为 0 但说明里写着仍在处理（GoePay 上游的退款结果未定时就是这样应答的）→ Processing；
//   - 网络超时、没有见过的返回码、说明里表示结果不确定的，返回 error（结果未知），调用方**不要自动重试**。
//
// 协议没有退款查询接口：处理中与结果未知的退款由网关转为「异常待人工」，管理员到上游核实后处理。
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
	code, msg := r.str("code"), r.str("msg")
	switch code {
	case "0":
		if containsAny(msg, "处理中", "受理", "请稍后", "processing", "pending") {
			return &channel.RefundResult{Status: channel.StatusProcessing, APIRefundNo: r.str("refund_no"), Msg: msg}, nil
		}
		return &channel.RefundResult{Status: channel.StatusSuccess, APIRefundNo: r.str("refund_no"), Msg: msg}, nil
	case "-1", "-2", "-3", "-4", "-5":
		if !containsAny(msg, "处理中", "超时", "结果未知", "timeout", "timed out", "processing") {
			return &channel.RefundResult{Status: channel.StatusFailed, Msg: chutil.FirstNonEmpty(msg, "上游退款失败")}, nil
		}
	}
	return nil, &chutil.NetError{Err: errors.New("上游没有给出明确的退款结果（code=" + chutil.TruncateBytes(code, 20) + "）：" + chutil.TruncateBytes(msg, 200))}
}

func containsAny(s string, words ...string) bool {
	s = strings.ToLower(s)
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}
