package mock

import (
	"context"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
)

// refundOverride 允许单笔退款覆盖通道配置：退款原因以 mock:fail / mock:processing / mock:success 开头时按其执行，
// 便于在同一条通道上测试补偿与收敛流程。
func refundOverride(reason, def string) string {
	if rest, ok := strings.CutPrefix(reason, "mock:"); ok {
		for _, v := range []string{"fail", "processing", "success"} {
			if strings.HasPrefix(rest, v) {
				return v
			}
		}
	}
	return def
}

// Refund 模拟退款，结果由通道参数 refund_result 决定（默认成功）。天然幂等：同一退款单号得到相同结果。
func (p *Plugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	if req.Amount <= 0 || req.Amount > req.Order.Amount {
		return nil, channel.NewError("", "退款金额不正确")
	}
	return refundResult(req.RefundNo, status(refundOverride(req.Reason, cfg(req.Channel, "refund_result", "success")))), nil
}

// RefundQuery 模拟退款查询：refund_result 为处理中时返回 refund_query_result（默认成功），否则与 Refund 一致。
func (p *Plugin) RefundQuery(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.RefundNo == "" {
		return nil, channel.NewError("", "退款请求不完整")
	}
	st := status(refundOverride(req.Reason, cfg(req.Channel, "refund_result", "success")))
	if st == channel.StatusProcessing {
		st = status(cfg(req.Channel, "refund_query_result", "success"))
	}
	return refundResult(req.RefundNo, st), nil
}

func refundResult(refundNo string, st channel.RefundStatus) *channel.RefundResult {
	res := &channel.RefundResult{Status: st, APIRefundNo: "MOCKR" + refundNo}
	if st == channel.StatusFailed {
		res.Msg = "测试通道：模拟退款失败"
	}
	return res
}
