package wxpayn

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/nodeloc/goepay/internal/channel"
)

// Query 主动查单（按商户订单号）。未支付或订单不存在返回 (nil, nil)。
func (p *Plugin) Query(ctx context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	if o == nil || o.TradeNo == "" {
		return nil, errors.New("wxpayn: 订单为空")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return nil, err
	}
	var t transaction
	err = p.call(ctx, c, request{
		method: http.MethodGet,
		path:   "/v3/pay/transactions/out-trade-no/" + url.PathEscape(o.TradeNo),
		query:  url.Values{"mchid": {c.mchID}},
	}, &t)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.notFound() {
			return nil, nil
		}
		return nil, asChannelError("微信支付查单失败：", err)
	}
	if t.TradeState != "SUCCESS" {
		return nil, nil
	}
	if t.OutTradeNo != o.TradeNo || t.MchID != c.mchID {
		return nil, errors.New("wxpayn: 查单结果与请求的订单不一致")
	}
	return t.paid()
}

// Close 关闭未支付订单。订单不存在或已关闭视为成功；已支付返回错误。
func (p *Plugin) Close(ctx context.Context, ch *channel.Channel, o *channel.Order) error {
	if o == nil || o.TradeNo == "" {
		return errors.New("wxpayn: 订单为空")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return err
	}
	err = p.call(ctx, c, request{
		method: http.MethodPost,
		path:   "/v3/pay/transactions/out-trade-no/" + url.PathEscape(o.TradeNo) + "/close",
		body:   map[string]string{"mchid": c.mchID},
	}, nil)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && (ae.notFound() || ae.is("ORDER_CLOSED", "ORDERCLOSED")) {
			return nil
		}
		return asChannelError("微信支付关单失败：", err)
	}
	return nil
}
