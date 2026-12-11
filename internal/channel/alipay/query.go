package alipay

import (
	"context"
	"errors"

	"github.com/nodeloc/goepay/internal/channel"
)

// Query 主动查单（alipay.trade.query）。未支付或交易不存在返回 (nil, nil)。
func (p *Plugin) Query(ctx context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	if o == nil {
		return nil, errors.New("alipay: 订单为空")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return nil, err
	}
	resp, err := p.execute(ctx, c, "alipay.trade.query", map[string]any{"out_trade_no": o.TradeNo}, nil)
	if err != nil {
		var ae *apiError
		// 网页支付在买家登录支付宝之前不会创建交易，查不到属于正常的「未支付」。
		if errors.As(err, &ae) && ae.SubCode == "ACQ.TRADE_NOT_EXIST" {
			return nil, nil
		}
		return nil, asChannelError("支付宝查单失败：", err)
	}
	switch resp.str("trade_status") {
	case "TRADE_SUCCESS", "TRADE_FINISHED":
		return paidFromTrade(resp, "send_pay_date", o.TradeNo)
	}
	return nil, nil
}

// Close 关闭未支付交易（alipay.trade.close）。交易尚未创建视为成功。
func (p *Plugin) Close(ctx context.Context, ch *channel.Channel, o *channel.Order) error {
	if o == nil {
		return errors.New("alipay: 订单为空")
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return err
	}
	_, err = p.execute(ctx, c, "alipay.trade.close", map[string]any{"out_trade_no": o.TradeNo}, nil)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.SubCode == "ACQ.TRADE_NOT_EXIST" {
			return nil
		}
		return asChannelError("支付宝关单失败：", err)
	}
	return nil
}
