package wxpay

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Submit 向微信支付下单：
//
//	app   → 5 APP 支付，返回 APP 调起参数
//	jsapi → 2 JSAPI 支付，需 SubOpenID（缺失返回 ErrNeedOpenID）
//	scan  → 付款码（micropay）
//	jump  → 3 H5 支付的 mweb_url
//	web   → 按设备与已启用子产品自动选择，见 web()
func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("wxpay: 下单请求不完整")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	has := req.Channel.HasAppType
	switch req.Method {
	case channel.MethodApp:
		if !has(appAPP) {
			return nil, channel.ErrNotSupported
		}
		return p.appPay(ctx, c, req)
	case channel.MethodJSAPI:
		if !has(appJSAPI) {
			return nil, channel.ErrNotSupported
		}
		return p.jsapiPay(ctx, c, req)
	case channel.MethodScan:
		return p.scanPay(ctx, c, req)
	case channel.MethodJump:
		// 只有 H5 支付能给出浏览器可跳转的地址，且微信内置浏览器不允许使用 H5 支付。
		if !has(appH5) || req.Device == channel.DeviceWechat {
			return nil, channel.ErrNotSupported
		}
		return p.h5Pay(ctx, c, req)
	case channel.MethodWeb, "":
		return p.web(ctx, c, req)
	default:
		return nil, channel.ErrNotSupported
	}
}

// web 是通用网页支付的场景选择。
//
//	微信内：    JSAPI（已有 openid 直接下单；否则返回 ErrNeedOpenID 让网关先做公众号授权）> Native 二维码（长按识别）
//	手机浏览器：H5 支付(跳转) > Native 二维码 > 收银台二维码（扫码进微信后走 JSAPI）
//	电脑浏览器：Native 二维码 > 收银台二维码
func (p *Plugin) web(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	ch := req.Channel
	has := ch.HasAppType
	switch req.Device {
	case channel.DeviceWechat:
		if has(appJSAPI) {
			if req.SubOpenID != "" {
				return p.jsapiPay(ctx, c, req)
			}
			// 未绑定公众号时网关无法完成授权；此时若开通了 Native 就退而展示二维码。
			if ch.WxMP != nil || !has(appNative) {
				return nil, channel.ErrNeedOpenID
			}
		}
		if has(appNative) {
			return p.nativePay(ctx, c, req)
		}
		return nil, channel.ErrNotSupported
	case channel.DevicePC, "":
		return p.qrcode(ctx, c, req)
	default:
		if has(appH5) {
			return p.h5Pay(ctx, c, req)
		}
		return p.qrcode(ctx, c, req)
	}
}

// qrcode 返回用微信扫码即可支付的二维码：优先 Native；只开通 JSAPI 且绑定了公众号时，
// 用平台收银台地址（CashierURL）作为二维码内容，买家扫码后在微信内重新进入 Submit 走 JSAPI。
func (p *Plugin) qrcode(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	ch := req.Channel
	switch {
	case ch.HasAppType(appNative):
		return p.nativePay(ctx, c, req)
	case ch.HasAppType(appJSAPI) && ch.WxMP != nil && req.CashierURL != "":
		return &channel.PayResult{Type: channel.ResultQRCode, QRCode: req.CashierURL}, nil
	}
	return nil, channel.ErrNotSupported
}

// expireAt 计算 time_expire：取订单过期时间，未设置则 2 小时；微信要求与下单时间至少间隔数分钟，这里保证不少于 5 分钟。
func (p *Plugin) expireAt(o *channel.Order) string {
	now := p.deps.Now()
	t := o.ExpireAt
	if t.IsZero() {
		t = now.Add(2 * time.Hour)
	}
	if min := now.Add(5 * time.Minute); t.Before(min) {
		t = min
	}
	return t.In(chutil.Beijing).Format(wxTimeLayout)
}

// body 处理商品描述：微信限制 127 字节，为空时用订单号兜底。
func body(o *channel.Order) string {
	name := strings.TrimSpace(o.Name)
	if name == "" {
		return o.TradeNo
	}
	return chutil.TruncateBytes(name, 127)
}

func clientIP(o *channel.Order) string {
	return chutil.FirstNonEmpty(o.ClientIP, "127.0.0.1")
}

// unifiedOrder 统一下单。appID 为空时使用通道 appid。
func (p *Plugin) unifiedOrder(ctx context.Context, c *config, req *channel.PayRequest, appID, tradeType string, extra map[string]string) (map[string]string, error) {
	o := req.Order
	params := c.trade(appID)
	params["body"] = body(o)
	params["out_trade_no"] = o.TradeNo
	params["total_fee"] = fen(o.Amount)
	params["spbill_create_ip"] = clientIP(o)
	params["time_expire"] = p.expireAt(o)
	params["notify_url"] = req.NotifyURL
	params["trade_type"] = tradeType
	if req.ProfitSharing {
		// 要求微信冻结这笔资金，之后才能调用分账接口。
		params["profit_sharing"] = "Y"
	}
	for k, v := range extra {
		params[k] = v
	}
	data, err := p.call(ctx, c, "/pay/unifiedorder", params, callOpt{})
	if err != nil {
		return nil, asChannelError("微信支付下单失败：", err)
	}
	return data, nil
}

// nativePay 扫码支付，返回 code_url。
func (p *Plugin) nativePay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	data, err := p.unifiedOrder(ctx, c, req, "", "NATIVE", map[string]string{"product_id": "01001"})
	if err != nil {
		return nil, err
	}
	if data["code_url"] == "" {
		return nil, channel.NewError("", "微信支付下单失败：未返回二维码")
	}
	return &channel.PayResult{Type: channel.ResultQRCode, QRCode: data["code_url"]}, nil
}

// jsapiAppID 决定 JSAPI 下单所用的 appid：商户传入的 SubAppID > 通道绑定的公众号/小程序 > 通道 appid。
// openid 与 appid 必须配套，否则微信会拒绝下单。
func jsapiAppID(c *config, req *channel.PayRequest) string {
	if req.SubAppID != "" {
		return req.SubAppID
	}
	ch := req.Channel
	if req.IsApplet {
		if ch.WxMini != nil && ch.WxMini.AppID != "" {
			return ch.WxMini.AppID
		}
	} else if ch.WxMP != nil && ch.WxMP.AppID != "" {
		return ch.WxMP.AppID
	}
	return c.defaultAppID()
}

// jsapiPay 公众号 / 小程序支付，返回前端调起参数（WeixinJSBridge / wx.requestPayment）。
func (p *Plugin) jsapiPay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	if req.SubOpenID == "" {
		return nil, channel.ErrNeedOpenID
	}
	appID := jsapiAppID(c, req)
	data, err := p.unifiedOrder(ctx, c, req, appID, "JSAPI", map[string]string{c.openIDKey(appID): req.SubOpenID})
	if err != nil {
		return nil, err
	}
	if data["prepay_id"] == "" {
		return nil, channel.NewError("", "微信支付下单失败：未返回预支付单号")
	}
	params := map[string]string{
		"appId":     appID,
		"timeStamp": strconv.FormatInt(p.deps.Now().Unix(), 10),
		"nonceStr":  p.nonce(),
		"package":   "prepay_id=" + data["prepay_id"],
		"signType":  "MD5",
	}
	params["paySign"] = sign(params, c.key, "MD5")
	return &channel.PayResult{Type: channel.ResultJSAPI, Data: params}, nil
}

// appPay APP 支付，返回 SDK 调起参数。
func (p *Plugin) appPay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	appID := chutil.FirstNonEmpty(req.SubAppID, c.defaultAppID())
	data, err := p.unifiedOrder(ctx, c, req, appID, "APP", nil)
	if err != nil {
		return nil, err
	}
	if data["prepay_id"] == "" {
		return nil, channel.NewError("", "微信支付下单失败：未返回预支付单号")
	}
	params := map[string]string{
		"appid":     appID,
		"partnerid": c.partnerID(appID),
		"prepayid":  data["prepay_id"],
		"package":   "Sign=WXPay",
		"noncestr":  p.nonce(),
		"timestamp": strconv.FormatInt(p.deps.Now().Unix(), 10),
	}
	params["sign"] = sign(params, c.key, "MD5")
	return &channel.PayResult{Type: channel.ResultApp, Data: params}, nil
}

// h5Pay H5 支付，返回拉起微信的中间页地址；支付完成后微信跳回 ReturnURL。
func (p *Plugin) h5Pay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	wapName := "收银台"
	if u, err := url.Parse(req.SiteURL); err == nil && u.Host != "" {
		wapName = u.Host
	}
	scene, err := json.Marshal(map[string]any{
		"h5_info": map[string]string{"type": "Wap", "wap_url": req.SiteURL, "wap_name": wapName},
	})
	if err != nil {
		return nil, err
	}
	data, err := p.unifiedOrder(ctx, c, req, "", "MWEB", map[string]string{"scene_info": string(scene)})
	if err != nil {
		return nil, err
	}
	mweb := data["mweb_url"]
	if mweb == "" {
		return nil, channel.NewError("", "微信支付下单失败：未返回支付链接")
	}
	if req.ReturnURL != "" {
		sep := "&"
		if !strings.Contains(mweb, "?") {
			sep = "?"
		}
		mweb += sep + "redirect_url=" + url.QueryEscape(req.ReturnURL)
	}
	return &channel.PayResult{Type: channel.ResultJump, URL: mweb}, nil
}

// paidFrom 从 micropay / orderquery / 通知报文提取支付结果。
func paidFrom(data map[string]string) (*channel.PaidInfo, error) {
	info := &channel.PaidInfo{
		APITradeNo: data["transaction_id"],
		Buyer:      chutil.FirstNonEmpty(data["openid"], data["sub_openid"]),
		PaidAt:     chutil.ParseBeijing(wxTimeLayout, data["time_end"]),
	}
	if s := data["total_fee"]; s != "" {
		amt, err := parseFen(s)
		if err != nil {
			return nil, err
		}
		info.Amount = amt
	}
	return info, nil
}

// scanPay 付款码支付。买家需要输入密码时（USERPAYING）轮询查单，超时后撤销订单。
func (p *Plugin) scanPay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	if req.AuthCode == "" {
		return nil, channel.NewError("", "缺少付款码")
	}
	o := req.Order
	params := c.trade("")
	params["body"] = body(o)
	params["out_trade_no"] = o.TradeNo
	params["total_fee"] = fen(o.Amount)
	params["spbill_create_ip"] = clientIP(o)
	params["auth_code"] = req.AuthCode
	if req.ProfitSharing {
		params["profit_sharing"] = "Y"
	}
	data, err := p.call(ctx, c, "/pay/micropay", params, callOpt{})
	if err == nil {
		paid, err := paidFrom(data)
		if err != nil {
			return nil, err
		}
		return &channel.PayResult{Type: channel.ResultScan, Paid: paid}, nil
	}
	var ae *apiError
	if !errors.As(err, &ae) {
		return nil, err
	}
	if ae.Code != "USERPAYING" && !ae.unknownOutcome() {
		return nil, asChannelError("", err)
	}
	if ae.Code == "USERPAYING" {
		if err := p.sleep(ctx, p.scanFirstWait); err != nil {
			return nil, err
		}
	}
	for i := 0; i < p.scanAttempts; i++ {
		if err := p.sleep(ctx, p.scanInterval); err != nil {
			return nil, err
		}
		q := c.trade("")
		q["out_trade_no"] = o.TradeNo
		data, err := p.call(ctx, c, "/pay/orderquery", q, callOpt{})
		if err != nil {
			return nil, asChannelError("微信支付失败！订单查询失败：", err)
		}
		switch data["trade_state"] {
		case "SUCCESS":
			paid, err := paidFrom(data)
			if err != nil {
				return nil, err
			}
			return &channel.PayResult{Type: channel.ResultScan, Paid: paid}, nil
		case "USERPAYING":
		default:
			return nil, channel.NewError("", "微信支付失败！订单超时或用户取消支付")
		}
	}
	// 仍未支付：撤销订单，避免买家稍后付款而平台订单已失败。撤销需要证书，且不受原请求取消的影响。
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	r := c.trade("")
	r["out_trade_no"] = o.TradeNo
	if _, err := p.call(cctx, c, "/secapi/pay/reverse", r, callOpt{cert: true}); err != nil {
		p.deps.Logger.WarnContext(ctx, "wxpay: 付款码支付超时后撤销订单失败", "trade_no", o.TradeNo, "err", err.Error())
	}
	return nil, channel.NewError("", "微信支付失败！订单已超时")
}
