package wxpayn

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Submit 向微信支付下单（场景选择与 APIv2 通道完全一致，只是没有付款码）：
//
//	app   → 5 APP 支付，返回 APP 调起参数
//	jsapi → 2 JSAPI 支付，需 SubOpenID（缺失返回 ErrNeedOpenID）
//	scan  → APIv3 不提供付款码支付，返回 ErrNotSupported
//	jump  → 3 H5 支付的 h5_url
//	web   → 按设备与已启用子产品自动选择，见 web()
func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("wxpayn: 下单请求不完整")
	}
	c, err := loadTradeConfig(req.Channel)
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
	case channel.MethodJump:
		// 只有 H5 支付能给出浏览器可跳转的地址，且微信内置浏览器不允许使用 H5 支付。
		if !has(appH5) || req.Device == channel.DeviceWechat {
			return nil, channel.ErrNotSupported
		}
		return p.h5Pay(ctx, c, req)
	case channel.MethodWeb, "":
		return p.web(ctx, c, req)
	default: // 含 MethodScan：付款码支付只存在于 APIv2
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

// expireAt 计算 time_expire（RFC 3339，北京时间）：取订单过期时间，未设置则 2 小时，且保证不少于 5 分钟。
func (p *Plugin) expireAt(o *channel.Order) string {
	now := p.deps.Now()
	t := o.ExpireAt
	if t.IsZero() {
		t = now.Add(2 * time.Hour)
	}
	if min := now.Add(5 * time.Minute); t.Before(min) {
		t = min
	}
	return t.In(chutil.Beijing).Format(time.RFC3339)
}

// description 处理商品描述：微信限制 127 字节，为空时用订单号兜底。
func description(o *channel.Order) string {
	name := strings.TrimSpace(o.Name)
	if name == "" {
		return o.TradeNo
	}
	return chutil.TruncateBytes(name, 127)
}

// prepay 是各下单接口的应答。
type prepay struct {
	CodeURL  string `json:"code_url"`
	PrepayID string `json:"prepay_id"`
	H5URL    string `json:"h5_url"`
}

// createOrder 调用 /v3/pay/transactions/{kind}（服务商模式为 /v3/pay/partner/transactions/{kind}）下单。
// appID 是买家 openid / APP 所属的 AppID，为空时使用通道 appid；extra 用来追加 payer、h5_info 等。
func (p *Plugin) createOrder(ctx context.Context, c *config, req *channel.PayRequest, kind, appID string, extra func(body, scene map[string]any)) (*prepay, error) {
	o := req.Order
	scene := map[string]any{"payer_client_ip": chutil.FirstNonEmpty(o.ClientIP, "127.0.0.1")}
	body := map[string]any{
		"description":  description(o),
		"out_trade_no": o.TradeNo,
		"time_expire":  p.expireAt(o),
		"notify_url":   req.NotifyURL,
		"amount":       map[string]any{"total": fen(o.Amount), "currency": "CNY"},
		"scene_info":   scene,
	}
	c.orderIdentity(body, appID)
	if req.ProfitSharing {
		// 要求微信冻结这笔资金，之后才能调用分账接口。
		body["settle_info"] = map[string]any{"profit_sharing": true}
	}
	if extra != nil {
		extra(body, scene)
	}
	var out prepay
	err := p.call(ctx, c, request{method: http.MethodPost, path: c.txPath(kind), body: body}, &out)
	if err != nil {
		return nil, asChannelError("微信支付下单失败：", err)
	}
	return &out, nil
}

// nativePay 扫码支付，返回 code_url。
func (p *Plugin) nativePay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	out, err := p.createOrder(ctx, c, req, "native", "", nil)
	if err != nil {
		return nil, err
	}
	if out.CodeURL == "" {
		return nil, channel.NewError("", "微信支付下单失败：未返回二维码")
	}
	return &channel.PayResult{Type: channel.ResultQRCode, QRCode: out.CodeURL}, nil
}

// jsapiAppID 决定 JSAPI 下单所用的 appid：商户传入的 SubAppID > 通道绑定的公众号/小程序 > 通道 appid
// （服务商模式下配置了子商户AppID 时优先于服务商 AppID）。openid 与 appid 必须配套，否则微信会拒绝下单；
// 服务商模式下它等于服务商 AppID 时以 sp_openid 下单，否则作为 sub_appid、以 sub_openid 下单。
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
// paySign 的签名串为 appId、timeStamp、nonceStr、package 四行。
func (p *Plugin) jsapiPay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	if req.SubOpenID == "" {
		return nil, channel.ErrNeedOpenID
	}
	appID := jsapiAppID(c, req)
	out, err := p.createOrder(ctx, c, req, "jsapi", appID, func(body, _ map[string]any) {
		body["payer"] = c.payer(appID, req.SubOpenID)
	})
	if err != nil {
		return nil, err
	}
	if out.PrepayID == "" {
		return nil, channel.NewError("", "微信支付下单失败：未返回预支付单号")
	}
	params := map[string]string{
		"appId":     appID,
		"timeStamp": strconv.FormatInt(p.deps.Now().Unix(), 10),
		"nonceStr":  p.nonce(),
		"package":   "prepay_id=" + out.PrepayID,
		"signType":  "RSA",
	}
	if params["paySign"], err = p.clientSign(c, params["appId"], params["timeStamp"], params["nonceStr"], params["package"]); err != nil {
		return nil, err
	}
	return &channel.PayResult{Type: channel.ResultJSAPI, Data: params}, nil
}

// appPay APP 支付，返回 SDK 调起参数。sign 的签名串为 appid、timestamp、noncestr、prepayid 四行。
// 服务商模式下 partnerid 与 appid 配套：服务商 AppID 配服务商商户号，子商户 AppID 配子商户号。
func (p *Plugin) appPay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	appID := chutil.FirstNonEmpty(req.SubAppID, c.defaultAppID())
	out, err := p.createOrder(ctx, c, req, "app", appID, nil)
	if err != nil {
		return nil, err
	}
	if out.PrepayID == "" {
		return nil, channel.NewError("", "微信支付下单失败：未返回预支付单号")
	}
	params := map[string]string{
		"appid":     appID,
		"partnerid": c.partnerID(appID),
		"prepayid":  out.PrepayID,
		"package":   "Sign=WXPay",
		"noncestr":  p.nonce(),
		"timestamp": strconv.FormatInt(p.deps.Now().Unix(), 10),
	}
	if params["sign"], err = p.clientSign(c, params["appid"], params["timestamp"], params["noncestr"], params["prepayid"]); err != nil {
		return nil, err
	}
	return &channel.PayResult{Type: channel.ResultApp, Data: params}, nil
}

// clientSign 为前端 / APP 调起参数签名。
func (p *Plugin) clientSign(c *config, parts ...string) (string, error) {
	priv, err := c.signer()
	if err != nil {
		return "", err
	}
	sig, err := signMessage(priv, parts...)
	if err != nil {
		return "", channel.NewError("", "签名失败，商户API私钥不正确")
	}
	return sig, nil
}

// h5Pay H5 支付，返回拉起微信的中间页地址；支付完成后微信跳回 ReturnURL。
func (p *Plugin) h5Pay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	appName := "收银台"
	if u, err := url.Parse(req.SiteURL); err == nil && u.Host != "" {
		appName = u.Host
	}
	out, err := p.createOrder(ctx, c, req, "h5", "", func(_, scene map[string]any) {
		scene["h5_info"] = map[string]any{"type": "Wap", "app_name": appName, "app_url": req.SiteURL}
	})
	if err != nil {
		return nil, err
	}
	h5 := out.H5URL
	if h5 == "" {
		return nil, channel.NewError("", "微信支付下单失败：未返回支付链接")
	}
	if req.ReturnURL != "" {
		sep := "&"
		if !strings.Contains(h5, "?") {
			sep = "?"
		}
		h5 += sep + "redirect_url=" + url.QueryEscape(req.ReturnURL)
	}
	return &channel.PayResult{Type: channel.ResultJump, URL: h5}, nil
}

// transaction 是查单接口与支付回调（解密后）共用的交易对象。普通模式用 appid / mchid / payer.openid，
// 服务商模式用 sp_appid / sp_mchid / sub_appid / sub_mchid / payer.sp_openid / payer.sub_openid。
type transaction struct {
	AppID         string `json:"appid"`
	MchID         string `json:"mchid"`
	SpAppID       string `json:"sp_appid"`
	SpMchID       string `json:"sp_mchid"`
	SubAppID      string `json:"sub_appid"`
	SubMchID      string `json:"sub_mchid"`
	OutTradeNo    string `json:"out_trade_no"`
	TransactionID string `json:"transaction_id"`
	TradeState    string `json:"trade_state"`
	SuccessTime   string `json:"success_time"`
	Payer         struct {
		OpenID    string `json:"openid"`
		SpOpenID  string `json:"sp_openid"`
		SubOpenID string `json:"sub_openid"`
	} `json:"payer"`
	Amount *struct {
		Total    int64  `json:"total"`    // 订单总金额（分），币种为 Currency
		Currency string `json:"currency"` // 标价币种，境内商户恒为 CNY；payer_currency 是买家的支付币种，不影响标价
	} `json:"amount"`
}

// paid 把已支付的交易转成 PaidInfo。
//
// 交易对象必须给出以人民币计的正数金额，否则不作为支付成功（返回错误）：网关按金额核对订单，
// 缺了 amount、金额为 0，或标价币种（amount.currency）不是 CNY 时都无从核对。
func (t *transaction) paid() (*channel.PaidInfo, error) {
	if t.TransactionID == "" {
		return nil, errors.New("wxpayn: 缺少微信订单号")
	}
	if t.Amount == nil {
		return nil, errors.New("wxpayn: 上游支付结果缺少金额，不予入账")
	}
	if cur := t.Amount.Currency; cur != "" && !strings.EqualFold(cur, "CNY") {
		return nil, errors.New("wxpayn: 上游交易的标价币种不是人民币，不予入账")
	}
	amt, err := parseFen(t.Amount.Total)
	if err != nil {
		return nil, err
	}
	if amt <= 0 {
		return nil, errors.New("wxpayn: 上游返回的金额不是正数，不予入账")
	}
	// 服务商模式优先记 sp_openid：同一买家在所有子商户下相同，便于平台级的风控与黑名单。
	info := &channel.PaidInfo{APITradeNo: t.TransactionID, Amount: amt,
		Buyer: chutil.FirstNonEmpty(t.Payer.OpenID, t.Payer.SpOpenID, t.Payer.SubOpenID)}
	if ts, err := time.Parse(time.RFC3339, t.SuccessTime); err == nil {
		info.PaidAt = ts
	}
	return info, nil
}
