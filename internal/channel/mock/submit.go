package mock

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Submit 模拟下单。为了让一条测试通道覆盖网关的全部分支，返回类型随接口类型与设备变化：
//
//	scan   → scan（立即支付成功；付款码以 fail 开头则失败）
//	jsapi  → jsapi（缺 openid 返回 ErrNeedOpenID）
//	app    → app
//	applet → urlscheme
//	jump   → jump（mock 买家页）
//	web    → 微信内：need_openid=1 且无 openid 返回 ErrNeedOpenID；带 openid 返回 jsapi；否则二维码
//	         手机浏览器：jump；支付宝内：html（自动提交表单）；其余（电脑、QQ）：qrcode
//
// 通道参数 submit_result 可把 web / jump 的结果固定为 qrcode / jump / html，或让下单直接失败（error）。
func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("mock: 下单请求不完整")
	}
	ch, o := req.Channel, req.Order
	if chutil.Cfg(ch, "secret") == "" {
		return nil, channel.NewError("", "测试通道未配置通知签名密钥")
	}
	forced := chutil.Cfg(ch, "submit_result")
	if forced == "error" {
		return nil, channel.NewError("MOCK_SUBMIT_FAIL", "测试通道：模拟下单失败")
	}
	payURL := PayURL(req.SiteURL, o.TradeNo)

	switch req.Method {
	case channel.MethodScan:
		if req.AuthCode == "" {
			return nil, channel.NewError("", "缺少付款码")
		}
		if strings.HasPrefix(req.AuthCode, "fail") {
			return nil, channel.NewError("MOCK_SCAN_FAIL", "测试通道：模拟付款码支付失败")
		}
		return &channel.PayResult{Type: channel.ResultScan, Paid: &channel.PaidInfo{
			APITradeNo: apiTradeNo(o.TradeNo), Buyer: "mock_scan_buyer", Amount: o.Amount, PaidAt: p.deps.Now(),
		}}, nil
	case channel.MethodJSAPI:
		if req.SubOpenID == "" {
			return nil, channel.ErrNeedOpenID
		}
		return p.jsapi(req, payURL), nil
	case channel.MethodApp:
		return &channel.PayResult{Type: channel.ResultApp, Data: map[string]string{
			"mock": "1", "trade_no": o.TradeNo, "amount": o.Amount.String(), "pay_url": payURL,
		}}, nil
	case channel.MethodApplet:
		return &channel.PayResult{Type: channel.ResultURLScheme, URL: "weixin://dl/business/?t=mock" + url.QueryEscape(o.TradeNo)}, nil
	case channel.MethodJump, channel.MethodWeb, "":
	default:
		return nil, channel.ErrNotSupported
	}

	kind := forced
	if kind == "" {
		kind = "qrcode"
		switch {
		case req.Method == channel.MethodJump:
			kind = "jump"
		case req.Device == channel.DeviceWechat:
			if req.SubOpenID != "" {
				return p.jsapi(req, payURL), nil
			}
			if chutil.Cfg(ch, "need_openid") == "1" {
				return nil, channel.ErrNeedOpenID
			}
		case req.Device == channel.DeviceMobile:
			kind = "jump"
		case req.Device == channel.DeviceAlipay:
			kind = "html"
		}
	}
	switch kind {
	case "jump":
		return &channel.PayResult{Type: channel.ResultJump, URL: payURL}, nil
	case "html":
		html := chutil.AutoSubmitForm(payURL, "GET", "正在跳转到模拟支付页面，如未自动跳转请点击此处", url.Values{"from": {"form"}})
		return &channel.PayResult{Type: channel.ResultHTML, HTML: html}, nil
	default:
		return &channel.PayResult{Type: channel.ResultQRCode, QRCode: payURL}, nil
	}
}

// jsapi 返回一组假的调起参数；前端拿到后打开 pay_url 即可完成模拟支付。
func (p *Plugin) jsapi(req *channel.PayRequest, payURL string) *channel.PayResult {
	return &channel.PayResult{Type: channel.ResultJSAPI, Data: map[string]string{
		"mock": "1", "trade_no": req.Order.TradeNo, "openid": req.SubOpenID,
		"appid": req.SubAppID, "amount": req.Order.Amount.String(), "pay_url": payURL,
	}}
}

// apiTradeNo 生成模拟的上游订单号。
func apiTradeNo(tradeNo string) string { return "MOCK" + tradeNo }
