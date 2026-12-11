package wxpay

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// xmlAck 生成微信要求的应答报文。
func xmlAck(ok bool, msg string) channel.Ack {
	code := "SUCCESS"
	if !ok {
		code = "FAIL"
	}
	body := "<xml><return_code><![CDATA[" + code + "]]></return_code><return_msg><![CDATA[" + msg + "]]></return_msg></xml>"
	return channel.Ack{Status: http.StatusOK, ContentType: "text/xml; charset=utf-8", Body: []byte(body)}
}

// Notify 验签并解析微信支付结果通知。
//
// 校验顺序：报文大小与格式（禁止 DOCTYPE/实体）→ return_code → 签名（常数时间比较）→ mch_id → 业务结果。
// appid 不做严格相等校验：商户可通过 SubAppID 使用自己的公众号/小程序下单，通知里的 appid 就是那个值，
// 无状态的插件无从得知；签名与商户号一致已足以证明通知来自本商户号。appid 与通道已知的都不相同时记一条日志。
func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	fail := func(msg string) (*channel.NotifyResult, error) {
		return &channel.NotifyResult{Ack: xmlAck(false, msg)}, errors.New("wxpay: " + msg)
	}
	if req == nil || req.Channel == nil {
		return fail("通知请求不完整")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return &channel.NotifyResult{Ack: xmlAck(false, "配置错误")}, err
	}
	data, err := chutil.ParseFlatXML(req.Body, chutil.MaxXMLSize)
	if err != nil {
		return fail("报文格式错误")
	}
	if data["return_code"] != "SUCCESS" {
		return fail("通信标识不是 SUCCESS")
	}
	if !verifySign(data, c.key) {
		return fail("签名校验失败")
	}
	if data["mch_id"] != c.mchID || (c.sp() && data["sub_mch_id"] != c.subMchID) {
		return fail("商户号与通道配置不一致")
	}
	if data["appid"] == "" || data["out_trade_no"] == "" {
		return fail("缺少必要参数")
	}
	if appID := chutil.FirstNonEmpty(data["sub_appid"], data["appid"]); !knownAppID(c, req.Channel, appID) {
		p.deps.Logger.InfoContext(ctx, "wxpay: 通知的 appid 不是通道配置或绑定的 appid，按商户自带 appid 处理",
			"trade_no", data["out_trade_no"], "appid", appID)
	}
	res := &channel.NotifyResult{TradeNo: data["out_trade_no"], Ack: xmlAck(true, "OK")}
	if data["result_code"] != "SUCCESS" {
		// 验签通过但支付失败的通知：只需应答，不产生支付结果。
		return res, nil
	}
	if data["transaction_id"] == "" {
		return fail("缺少微信订单号")
	}
	// 金额缺失、不是正数，或标价币种不是人民币的通知不能当作支付成功（见 paidFrom）
	if cur := data["fee_type"]; cur != "" && !strings.EqualFold(cur, "CNY") {
		return fail("标价币种不是人民币")
	}
	paid, err := paidFrom(data, "")
	if err != nil {
		return fail("金额缺失或格式错误")
	}
	res.Paid = paid
	return res, nil
}

func knownAppID(c *config, ch *channel.Channel, appID string) bool {
	if appID == c.appID || (c.subAppID != "" && appID == c.subAppID) {
		return true
	}
	if ch.WxMP != nil && ch.WxMP.AppID == appID {
		return true
	}
	return ch.WxMini != nil && ch.WxMini.AppID == appID
}
