package alipay

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

const timeLayout = "2006-01-02 15:04:05"

// Submit 向支付宝下单：
//
//	app   → 6 APP 支付，返回 SDK 订单串
//	jsapi → 7 JSAPI 支付（alipay.trade.create），需 SubOpenID
//	scan  → 付款码（alipay.trade.pay）
//	jump  → 返回可直接跳转的 URL（手机网站/电脑网站支付的网关 GET 链接，或当面付二维码链接）
//	web   → 按设备与已启用子产品自动选择，见 web()
func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("alipay: 下单请求不完整")
	}
	c, err := loadConfig(req.Channel, true)
	if err != nil {
		return nil, err
	}
	has := req.Channel.HasAppType
	switch req.Method {
	case channel.MethodApp:
		if !has(appAPP) {
			return nil, channel.ErrNotSupported
		}
		return p.appPay(c, req)
	case channel.MethodJSAPI:
		if !has(appJSAPI) {
			return nil, channel.ErrNotSupported
		}
		return p.jsapiPay(ctx, c, req)
	case channel.MethodScan:
		return p.scanPay(ctx, c, req)
	case channel.MethodJump:
		return p.jump(ctx, c, req)
	case channel.MethodWeb, "":
		return p.web(ctx, c, req)
	default:
		return nil, channel.ErrNotSupported
	}
}

// web 是通用网页支付的场景选择。
//
//	支付宝客户端内：手机网站(表单) > 当面付(跳转到二维码链接) > JSAPI(需 SubOpenID) > 电脑网站(表单)
//	手机浏览器：    手机网站(表单) > 当面付(二维码) > 电脑网站(表单)
//	电脑浏览器：    电脑网站(表单) > 当面付(二维码) > 手机网站(二维码，用支付宝扫码后支付)
//	微信/QQ 内：    无法直接拉起支付宝，一律返回二维码
func (p *Plugin) web(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	has := req.Channel.HasAppType
	switch req.Device {
	case channel.DeviceAlipay:
		switch {
		case has(appWAP):
			return p.formPay(c, req, true)
		case has(appQR):
			qr, err := p.precreate(ctx, c, req)
			if err != nil {
				return nil, err
			}
			return &channel.PayResult{Type: channel.ResultJump, URL: qr}, nil
		case has(appJSAPI):
			return p.jsapiPay(ctx, c, req)
		case has(appPC):
			return p.formPay(c, req, false)
		}
	case channel.DeviceMobile:
		switch {
		case has(appWAP):
			return p.formPay(c, req, true)
		case has(appQR):
			return p.qrcode(ctx, c, req)
		case has(appPC):
			return p.formPay(c, req, false)
		}
	case channel.DeviceWechat, channel.DeviceQQ:
		return p.qrcode(ctx, c, req)
	default:
		if has(appPC) {
			return p.formPay(c, req, false)
		}
		return p.qrcode(ctx, c, req)
	}
	return nil, channel.ErrNotSupported
}

// qrcode 返回一个用支付宝扫码即可支付的二维码：
// 优先当面付（alipay.trade.precreate）；未开通时退而使用平台收银台地址（CashierURL，
// 买家扫码后在支付宝内重新进入 Submit）；网关未提供该地址时直接把手机/电脑网站支付的网关链接作为二维码内容。
func (p *Plugin) qrcode(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	has := req.Channel.HasAppType
	switch {
	case has(appQR):
		qr, err := p.precreate(ctx, c, req)
		if err != nil {
			return nil, err
		}
		return &channel.PayResult{Type: channel.ResultQRCode, QRCode: qr}, nil
	case has(appWAP), has(appPC):
		if req.CashierURL != "" {
			return &channel.PayResult{Type: channel.ResultQRCode, QRCode: req.CashierURL}, nil
		}
		u, err := p.payURL(c, req, has(appWAP))
		if err != nil {
			return nil, err
		}
		return &channel.PayResult{Type: channel.ResultQRCode, QRCode: u}, nil
	}
	return nil, channel.ErrNotSupported
}

// jump 只返回跳转 URL：手机端优先手机网站支付，电脑端优先电脑网站支付；
// 当面付的二维码链接本身也是可跳转的 https 地址（手机上会拉起支付宝）。
func (p *Plugin) jump(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	order := []string{appPC, appWAP, appQR}
	if req.Device != channel.DevicePC && req.Device != "" {
		order = []string{appWAP, appQR, appPC}
	}
	for _, app := range order {
		if !req.Channel.HasAppType(app) {
			continue
		}
		var (
			u   string
			err error
		)
		if app == appQR {
			u, err = p.precreate(ctx, c, req)
		} else {
			u, err = p.payURL(c, req, app == appWAP)
		}
		if err != nil {
			return nil, err
		}
		return &channel.PayResult{Type: channel.ResultJump, URL: u}, nil
	}
	return nil, channel.ErrNotSupported
}

// subject 处理商品名：支付宝限制 256 个字符，这里保守截到 128 个；为空时用订单号兜底。
func subject(o *channel.Order) string {
	name := strings.TrimSpace(o.Name)
	if name == "" {
		return o.TradeNo
	}
	if r := []rune(name); len(r) > 128 {
		name = string(r[:128])
	}
	return name
}

// expireAt 计算订单绝对超时时间：取订单过期时间，未设置则 2 小时，且至少留 1 分钟。
func (p *Plugin) expireAt(o *channel.Order) string {
	now := p.deps.Now()
	t := o.ExpireAt
	if t.IsZero() {
		t = now.Add(2 * time.Hour)
	}
	if min := now.Add(time.Minute); t.Before(min) {
		t = min
	}
	return t.In(chutil.Beijing).Format(timeLayout)
}

// orderBiz 组装各下单接口共用的 biz_content。
func (p *Plugin) orderBiz(c *config, req *channel.PayRequest) map[string]any {
	o := req.Order
	biz := map[string]any{
		"out_trade_no": o.TradeNo,
		"total_amount": o.Amount.String(),
		"subject":      subject(o),
		"time_expire":  p.expireAt(o),
	}
	if c.sellerID != "" {
		biz["seller_id"] = c.sellerID
	}
	if o.ClientIP != "" {
		biz["business_params"] = map[string]string{"mc_create_trade_ip": o.ClientIP}
	}
	freezeForShare(biz, req)
	return biz
}

// freezeForShare 在订单需要分账时要求支付宝冻结资金（extend_params.royalty_freeze），
// 否则交易成功后资金直接结算给卖家，无法再分账。
func freezeForShare(biz map[string]any, req *channel.PayRequest) {
	if req.ProfitSharing {
		biz["extend_params"] = map[string]string{"royalty_freeze": "true"}
	}
}

// pageParams 生成手机网站 / 电脑网站支付的已签名参数。
func (p *Plugin) pageParams(c *config, req *channel.PayRequest, wap bool) (url.Values, error) {
	biz := p.orderBiz(c, req)
	method := "alipay.trade.page.pay"
	biz["product_code"] = "FAST_INSTANT_TRADE_PAY"
	if wap {
		method = "alipay.trade.wap.pay"
		biz["product_code"] = "QUICK_WAP_WAY"
	}
	return p.buildParams(c, method, biz, map[string]string{
		"notify_url": req.NotifyURL,
		"return_url": req.ReturnURL,
	})
}

// formPay 返回自动提交到支付宝网关的表单。
func (p *Plugin) formPay(c *config, req *channel.PayRequest, wap bool) (*channel.PayResult, error) {
	params, err := p.pageParams(c, req, wap)
	if err != nil {
		return nil, err
	}
	html := chutil.AutoSubmitForm(c.gateway+"?charset=UTF-8", "POST", "正在跳转到支付宝，如未自动跳转请点击此处", params)
	return &channel.PayResult{Type: channel.ResultHTML, HTML: html}, nil
}

// payURL 返回手机网站 / 电脑网站支付的网关 GET 链接。
func (p *Plugin) payURL(c *config, req *channel.PayRequest, wap bool) (string, error) {
	params, err := p.pageParams(c, req, wap)
	if err != nil {
		return "", err
	}
	sep := "?"
	if strings.Contains(c.gateway, "?") {
		sep = "&"
	}
	return c.gateway + sep + params.Encode(), nil
}

// precreate 当面付预下单，返回二维码链接。
func (p *Plugin) precreate(ctx context.Context, c *config, req *channel.PayRequest) (string, error) {
	resp, err := p.execute(ctx, c, "alipay.trade.precreate", p.orderBiz(c, req), map[string]string{"notify_url": req.NotifyURL})
	if err != nil {
		return "", asChannelError("支付宝下单失败：", err)
	}
	qr := resp.str("qr_code")
	if qr == "" {
		return "", channel.NewError("", "支付宝下单失败：未返回二维码")
	}
	return qr, nil
}

// isUserID 判断买家标识是 2088 开头的 user_id 还是 openid。
func isUserID(id string) bool {
	if !strings.HasPrefix(id, "2088") {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// jsapiPay JSAPI 支付：创建交易后返回支付宝交易号，由前端 my.tradePay / AlipayJSBridge 调起。
// PayResult.Data 为交易号字符串（商户接口的 pay_info 直接就是这个交易号）。
func (p *Plugin) jsapiPay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	if req.SubOpenID == "" {
		return nil, channel.NewError("", "JSAPI支付缺少买家支付宝用户标识（sub_openid）")
	}
	biz := p.orderBiz(c, req)
	biz["product_code"] = "JSAPI_PAY"
	biz["op_app_id"] = chutil.FirstNonEmpty(req.SubAppID, c.appID)
	if isUserID(req.SubOpenID) {
		biz["buyer_id"] = req.SubOpenID
	} else {
		biz["op_buyer_open_id"] = req.SubOpenID
	}
	resp, err := p.execute(ctx, c, "alipay.trade.create", biz, map[string]string{"notify_url": req.NotifyURL})
	if err != nil {
		return nil, asChannelError("支付宝下单失败：", err)
	}
	tradeNo := resp.str("trade_no")
	if tradeNo == "" {
		return nil, channel.NewError("", "支付宝下单失败：未返回交易号")
	}
	return &channel.PayResult{Type: channel.ResultJSAPI, Data: tradeNo}, nil
}

// appPay APP 支付：本地签名生成 SDK 订单串，不请求上游。
func (p *Plugin) appPay(c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	params, err := p.buildParams(c, "alipay.trade.app.pay", p.orderBiz(c, req), map[string]string{"notify_url": req.NotifyURL})
	if err != nil {
		return nil, err
	}
	return &channel.PayResult{Type: channel.ResultApp, Data: params.Encode()}, nil
}

// paidFromTrade 从 alipay.trade.pay / alipay.trade.query 的响应提取支付结果。outTradeNo 是请求时用的商户订单号。
//
// 应答必须能证明「这笔交易就是本单、并且以人民币收到了多少钱」，否则一律不作为支付成功（返回错误）：
//   - 应答带了 out_trade_no 而与请求的不一致；
//   - 没有 total_amount，或金额不是正数——网关按金额核对订单，缺了它就无从核对；
//   - 标价币种 trans_currency 存在且不是 CNY：此时 total_amount 是外币金额，不能与人民币订单金额相比
//     （本插件下单时从不指定币种，正常交易不会出现；settle_currency / pay_currency 是结算与支付币种，不影响标价）。
func paidFromTrade(resp response, timeField, outTradeNo string) (*channel.PaidInfo, error) {
	if out := resp.str("out_trade_no"); out != "" && out != outTradeNo {
		return nil, errors.New("alipay: 上游返回的商户订单号与请求的订单不一致")
	}
	if cur := resp.str("trans_currency"); cur != "" && !strings.EqualFold(cur, "CNY") {
		return nil, errors.New("alipay: 上游交易的标价币种不是人民币，不予入账")
	}
	s := resp.str("total_amount")
	if s == "" {
		return nil, errors.New("alipay: 上游支付结果缺少金额，不予入账")
	}
	amt, err := money.Parse(s)
	if err != nil {
		return nil, errors.New("alipay: 上游返回的金额格式不正确")
	}
	if amt <= 0 {
		return nil, errors.New("alipay: 上游返回的金额不是正数，不予入账")
	}
	return &channel.PaidInfo{
		APITradeNo: resp.str("trade_no"),
		Buyer:      chutil.FirstNonEmpty(resp.str("buyer_user_id"), resp.str("buyer_open_id")),
		PaidAt:     chutil.ParseBeijing(timeLayout, resp.str(timeField)),
		Amount:     amt,
	}, nil
}
