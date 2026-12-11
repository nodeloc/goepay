package wxpay

import (
	"context"
	"errors"

	"github.com/nodeloc/goepay/internal/channel"
)

// Query 主动查单（orderquery）。未支付或订单不存在返回 (nil, nil)。
func (p *Plugin) Query(ctx context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	if o == nil {
		return nil, errors.New("wxpay: 订单为空")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return nil, err
	}
	params := c.trade("")
	params["out_trade_no"] = o.TradeNo
	data, err := p.call(ctx, c, "/pay/orderquery", params, callOpt{})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Code == "ORDERNOTEXIST" {
			return nil, nil
		}
		return nil, asChannelError("微信支付查单失败：", err)
	}
	if data["trade_state"] != "SUCCESS" {
		return nil, nil
	}
	if c.sp() && data["sub_mch_id"] != c.subMchID {
		return nil, errors.New("wxpay: 查单结果与请求的子商户不一致")
	}
	return paidFrom(data, o.TradeNo)
}

// Close 关闭未支付订单（closeorder）。订单不存在或已关闭视为成功；已支付返回错误。
func (p *Plugin) Close(ctx context.Context, ch *channel.Channel, o *channel.Order) error {
	if o == nil {
		return errors.New("wxpay: 订单为空")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return err
	}
	params := c.trade("")
	params["out_trade_no"] = o.TradeNo
	_, err = p.call(ctx, c, "/pay/closeorder", params, callOpt{})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && (ae.Code == "ORDERCLOSED" || ae.Code == "ORDERNOTEXIST") {
			return nil
		}
		return asChannelError("微信支付关单失败：", err)
	}
	return nil
}
