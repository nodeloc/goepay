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
// 证书模式下配置的支付宝公钥证书验签失败时，再用本进程已下载并经根证书校验过的轮换后证书试一次（见 certrotate.go）。
func (p *Plugin) verified(req *channel.NotifyRequest, params url.Values) error {
	if req == nil || req.Channel == nil {
		return errors.New("alipay: 通知请求不完整")
	}
	c, err := loadConfig(req.Channel, false)
	if err != nil {
		return err
	}
	if err := verifyParams(c.alipayPub, params); err != nil {
		if !c.certMode || p.verifyWithRotated(c, params) != nil {
			return err
		}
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
	if err := p.verified(req, params); err != nil {
		return fail, err
	}
	res := &channel.NotifyResult{TradeNo: params.Get("out_trade_no"), Ack: textAck("success")}
	// 只有这两个状态代表买家已付款；WAIT_BUYER_PAY、TRADE_CLOSED 等只需应答。
	switch params.Get("trade_status") {
	case "TRADE_SUCCESS", "TRADE_FINISHED":
	default:
		return res, nil
	}
	// 金额必须存在且为正数：网关按它核对订单金额，缺失或为 0 的通知不能当作支付成功
	amount, err := money.Parse(params.Get("total_amount"))
	if err != nil || amount <= 0 {
		fail.TradeNo = res.TradeNo
		return fail, errors.New("通知的金额缺失或格式不正确")
	}
	res.Paid = &channel.PaidInfo{
		APITradeNo: params.Get("trade_no"),
		Buyer:      chutil.FirstNonEmpty(params.Get("buyer_id"), params.Get("buyer_open_id")),
		Amount:     amount,
		PaidAt:     chutil.ParseBeijing(timeLayout, params.Get("gmt_payment")),
	}
	return res, nil
}

// Return 验签同步跳转参数，但不据此判定支付成功（Paid 恒为 nil）。
//
// 同步跳转经买家浏览器传递，不带 trade_status，且可以被重放到别的会话里；支付宝官方也要求以异步通知
// 或主动查单的结果为准。验签通过只说明「买家刚从支付宝回来」，网关随后会主动查单一次（trade.SyncUpstream）。
func (p *Plugin) Return(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	if req == nil {
		return nil, errors.New("alipay: 通知请求不完整")
	}
	params := req.Query
	if len(params) == 0 {
		params = req.Form
	}
	if err := p.verified(req, params); err != nil {
		return nil, channel.NewError("", "支付宝返回验证失败")
	}
	return &channel.NotifyResult{TradeNo: params.Get("out_trade_no")}, nil
}
