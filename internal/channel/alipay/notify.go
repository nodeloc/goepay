package alipay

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

// notifyParams 取通知参数：优先网关已解析的表单，其次原始 Body，最后是 query。
func notifyParams(req *channel.NotifyRequest) url.Values {
	if len(req.Form) > 0 {
		return req.Form
	}
	if len(req.Body) > 0 {
		if v, err := url.ParseQuery(string(req.Body)); err == nil && len(v) > 0 {
			return v
		}
	}
	return req.Query
}

// verified 完成异步通知与同步跳转共用的校验：验签、app_id、seller_id。
func verified(req *channel.NotifyRequest, params url.Values) error {
	if req == nil || req.Channel == nil {
		return errors.New("alipay: 通知请求不完整")
	}
	c, err := loadConfig(req.Channel, false)
	if err != nil {
		return err
	}
	if err := verifyParams(c.alipayPub, params); err != nil {
		return err
	}
	// 同一把支付宝公钥可能对应多个应用，必须确认通知属于本通道的应用。
	if params.Get("app_id") != c.appID {
		return errors.New("通知的 app_id 与通道配置不一致")
	}
	if c.sellerID != "" && params.Get("seller_id") != "" && params.Get("seller_id") != c.sellerID {
		return errors.New("通知的 seller_id 与通道配置不一致")
	}
	if params.Get("out_trade_no") == "" {
		return errors.New("通知缺少商户订单号")
	}
	return nil
}

// Notify 验签并解析支付宝异步通知。应答 success 表示已收到，fail 会让支付宝重试。
func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	fail := &channel.NotifyResult{Ack: textAck("fail")}
	if req == nil {
		return fail, errors.New("alipay: 通知请求不完整")
	}
	params := notifyParams(req)
	if err := verified(req, params); err != nil {
		return fail, err
	}
	res := &channel.NotifyResult{TradeNo: params.Get("out_trade_no"), Ack: textAck("success")}
	// 只有这两个状态代表买家已付款；WAIT_BUYER_PAY、TRADE_CLOSED 等只需应答。
	switch params.Get("trade_status") {
	case "TRADE_SUCCESS", "TRADE_FINISHED":
	default:
		return res, nil
	}
	amount, err := money.Parse(params.Get("total_amount"))
	if err != nil {
		fail.TradeNo = res.TradeNo
		return fail, errors.New("通知的金额格式不正确")
	}
	res.Paid = &channel.PaidInfo{
		APITradeNo: params.Get("trade_no"),
		Buyer:      chutil.FirstNonEmpty(params.Get("buyer_id"), params.Get("buyer_open_id")),
		Amount:     amount,
		PaidAt:     chutil.ParseBeijing(timeLayout, params.Get("gmt_payment")),
	}
	return res, nil
}

// Return 验签并解析同步跳转参数。支付宝只在付款成功后才带签名跳回 return_url，
// 因此验签通过即视为支付成功；金额仍交由上层与订单核对。
func (p *Plugin) Return(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	if req == nil {
		return nil, errors.New("alipay: 通知请求不完整")
	}
	params := req.Query
	if len(params) == 0 {
		params = req.Form
	}
	if err := verified(req, params); err != nil {
		return nil, channel.NewError("", "支付宝返回验证失败")
	}
	res := &channel.NotifyResult{TradeNo: params.Get("out_trade_no")}
	amount, err := money.Parse(params.Get("total_amount"))
	if err != nil || params.Get("trade_no") == "" {
		return res, nil
	}
	res.Paid = &channel.PaidInfo{APITradeNo: params.Get("trade_no"), Amount: amount}
	return res, nil
}
