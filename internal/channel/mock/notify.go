package mock

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

func textAck(body string) channel.Ack {
	return channel.Ack{Status: http.StatusOK, ContentType: "text/plain; charset=utf-8", Body: []byte(body)}
}

// Notify 验签并解析模拟的支付成功通知（参数由 SignNotify 生成）。
func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	fail := func(msg string) (*channel.NotifyResult, error) {
		return &channel.NotifyResult{Ack: textAck("fail")}, errors.New("mock: " + msg)
	}
	if req == nil || req.Channel == nil {
		return fail("通知请求不完整")
	}
	secret := chutil.Cfg(req.Channel, "secret")
	if secret == "" {
		// 没有密钥时任何人都能伪造通知，必须拒绝。
		return fail("通道未配置通知签名密钥")
	}
	params := req.Form
	if len(params) == 0 && len(req.Body) > 0 {
		params, _ = url.ParseQuery(string(req.Body))
	}
	if len(params) == 0 {
		params = req.Query
	}
	if !verifyNotify(secret, params) {
		return fail("签名校验失败")
	}
	amount, err := money.Parse(params.Get("amount"))
	if err != nil || params.Get("trade_no") == "" {
		return fail("通知参数不正确")
	}
	return &channel.NotifyResult{
		TradeNo: params.Get("trade_no"),
		Paid: &channel.PaidInfo{
			APITradeNo: params.Get("api_trade_no"),
			Buyer:      params.Get("buyer"),
			Amount:     amount,
			PaidAt:     p.deps.Now(),
		},
		Ack: textAck("success"),
	}, nil
}
