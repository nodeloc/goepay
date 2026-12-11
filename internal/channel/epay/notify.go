package epay

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

func textAck(body string) channel.Ack {
	return channel.Ack{Status: http.StatusOK, ContentType: "text/plain; charset=utf-8", Body: []byte(body)}
}

// parse 完成异步通知与同步跳转共用的验签与解析。V1 的通知是 GET，参数在 query 里；
// 也兼容个别上游用 POST 表单发通知。
//
// 任何参数值含 &（或键含 & / =）一律拒绝：V1 待签名串不转义，这类参数能让同一个签名对应另一种
// 参数切分（见 sanitizeValue）。正常上游带回的值都来自我们发出的、已剔除这些字符的参数。
func (p *Plugin) parse(req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	if req == nil || req.Channel == nil {
		return nil, errors.New("epay: 通知请求不完整")
	}
	c, err := p.loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	src := req.Query
	if src.Get("sign") == "" && len(req.Form) > 0 {
		src = req.Form
	}
	for k, vs := range src {
		if strings.ContainsAny(k, "&=") {
			return nil, errors.New("epay: 通知参数含非法字符")
		}
		for _, v := range vs {
			if strings.Contains(v, "&") {
				return nil, errors.New("epay: 通知参数含非法字符")
			}
		}
	}
	params := chutil.Flatten(src)
	if !verifyMD5(params, c.key) {
		return nil, errors.New("epay: 签名校验失败")
	}
	if params["pid"] != c.pid {
		return nil, errors.New("epay: 通知的商户ID与通道配置不一致")
	}
	if params["out_trade_no"] == "" {
		return nil, errors.New("epay: 通知缺少商户订单号")
	}
	res := &channel.NotifyResult{TradeNo: params["out_trade_no"]}
	if params["trade_status"] != "TRADE_SUCCESS" {
		return res, nil
	}
	// 金额必须存在且为正数：网关按它核对订单金额，缺失或为 0 的通知不能当作支付成功
	amount, err := money.Parse(params["money"])
	if err != nil || amount <= 0 {
		return nil, errors.New("epay: 通知的金额缺失或格式不正确")
	}
	res.Paid = &channel.PaidInfo{APITradeNo: params["trade_no"], Buyer: params["buyer"], Amount: amount}
	return res, nil
}

// Notify 验签并解析上游异步通知。应答 success 表示已收到。
func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	res, err := p.parse(req)
	if err != nil {
		return &channel.NotifyResult{Ack: textAck("fail")}, err
	}
	res.Ack = textAck("success")
	return res, nil
}

// Return 验签并解析同步跳转参数（与异步通知同一套参数与签名）。
func (p *Plugin) Return(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	res, err := p.parse(req)
	if err != nil {
		return nil, channel.NewError("", "支付返回验证失败")
	}
	return res, nil
}
