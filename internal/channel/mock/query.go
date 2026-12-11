package mock

import (
	"context"
	"errors"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Query 模拟查单：通道参数 query_paid=1 时返回已支付（用于测试补单），否则未支付。
func (p *Plugin) Query(ctx context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	if o == nil {
		return nil, errors.New("mock: 订单为空")
	}
	if chutil.Cfg(ch, "query_paid") != "1" {
		return nil, nil
	}
	return &channel.PaidInfo{
		APITradeNo: apiTradeNo(o.TradeNo), Buyer: "mock_query_buyer", Amount: o.Amount, PaidAt: p.deps.Now(),
	}, nil
}

// Close 模拟关单，总是成功。
func (p *Plugin) Close(ctx context.Context, ch *channel.Channel, o *channel.Order) error {
	if o == nil {
		return errors.New("mock: 订单为空")
	}
	return nil
}
