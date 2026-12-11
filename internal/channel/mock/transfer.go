package mock

import (
	"context"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/money"
)

// Transfer 模拟代付。收款账号的前缀优先于通道参数：
//
//	fail…            失败
//	pending…         处理中（TransferQuery 的结果见下）
//	其它             通道参数 transfer_result（默认成功）
func (p *Plugin) Transfer(ctx context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	if req == nil || req.BizNo == "" || req.Account == "" {
		return nil, channel.NewError("", "转账请求不完整")
	}
	if req.Amount <= 0 {
		return nil, channel.NewError("", "转账金额必须大于 0")
	}
	st := status(cfg(req.Channel, "transfer_result", "success"))
	switch {
	case strings.HasPrefix(req.Account, "fail"):
		st = channel.StatusFailed
	case strings.HasPrefix(req.Account, "pending"):
		st = channel.StatusProcessing
	}
	return p.transferResult(req.BizNo, st), nil
}

// TransferQuery 模拟代付查询：
//
//	fail…            失败
//	pendingfail…     失败（先处理中、后失败）
//	pendingforever…  一直处理中
//	pending…         成功（先处理中、后成功）
//	其它             通道参数 transfer_result；为处理中时查询返回成功
func (p *Plugin) TransferQuery(ctx context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	if req == nil || req.BizNo == "" {
		return nil, channel.NewError("", "转账请求不完整")
	}
	var st channel.RefundStatus
	switch {
	case strings.HasPrefix(req.Account, "fail"), strings.HasPrefix(req.Account, "pendingfail"):
		st = channel.StatusFailed
	case strings.HasPrefix(req.Account, "pendingforever"):
		st = channel.StatusProcessing
	case strings.HasPrefix(req.Account, "pending"):
		st = channel.StatusSuccess
	default:
		if st = status(cfg(req.Channel, "transfer_result", "success")); st == channel.StatusProcessing {
			st = channel.StatusSuccess
		}
	}
	return p.transferResult(req.BizNo, st), nil
}

func (p *Plugin) transferResult(bizNo string, st channel.RefundStatus) *channel.TransferResult {
	res := &channel.TransferResult{Status: st, APIOrderNo: "MOCKT" + bizNo}
	switch st {
	case channel.StatusSuccess:
		res.PaidAt = p.deps.Now()
	case channel.StatusFailed:
		res.Msg = "测试通道：模拟代付失败"
	}
	return res
}

// Balance 返回通道参数 balance 指定的余额（默认 10000.00 元）。
func (p *Plugin) Balance(ctx context.Context, ch *channel.Channel) (money.Amount, error) {
	amt, err := money.Parse(cfg(ch, "balance", defaultBalance))
	if err != nil {
		return 0, channel.NewError("", "测试通道的余额参数格式不正确")
	}
	return amt, nil
}
