package epay

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// Submit 向上游下单：
//
//	web  → 服务端调用上游 mapi.php，把返回的 payurl / qrcode / urlscheme 映射为 jump / qrcode / urlscheme；
//	       上游不提供 mapi.php 时，返回自动提交到上游 submit.php 的表单（html）
//	jump → 返回上游 submit.php 的带签名链接（买家打开后进入上游收银台）
//
// V1 协议没有 JSAPI / APP / 付款码接口，其余方法返回 ErrNotSupported。
func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("epay: 下单请求不完整")
	}
	c, err := p.loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	if req.Channel.PayType == "" {
		return nil, channel.NewError("", "通道未指定支付方式")
	}
	switch req.Method {
	case channel.MethodJump:
		form := signed(p.orderParams(c, req, false), c.key)
		return &channel.PayResult{Type: channel.ResultJump, URL: c.apiURL + "submit.php?" + form.Encode()}, nil
	case channel.MethodWeb, "":
		return p.mapi(ctx, c, req)
	default:
		return nil, channel.ErrNotSupported
	}
}

// orderParams 组装下单参数；api=true 时附带 mapi.php 需要的设备与 IP。
func (p *Plugin) orderParams(c *config, req *channel.PayRequest, api bool) map[string]string {
	o := req.Order
	params := map[string]string{
		"pid":          c.pid,
		"type":         req.Channel.PayType,
		"notify_url":   req.NotifyURL,
		"return_url":   req.ReturnURL,
		"out_trade_no": o.TradeNo,
		"name":         chutil.FirstNonEmpty(strings.TrimSpace(sanitizeValue(chutil.TruncateBytes(o.Name, 127))), o.TradeNo),
		"money":        o.Amount.String(),
	}
	if api {
		params["device"] = device(req.Device)
		params["clientip"] = o.ClientIP
	}
	return params
}

// device 把平台的设备枚举映射为易支付的 device 取值。
func device(d channel.Device) string {
	switch d {
	case channel.DeviceMobile, channel.DeviceWechat, channel.DeviceAlipay, channel.DeviceQQ:
		return string(d)
	}
	return "pc"
}

// mapi 服务端下单。
func (p *Plugin) mapi(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	status, r, err := p.request(ctx, c.apiURL+"mapi.php", signed(p.orderParams(c, req, true), c.key))
	if err != nil {
		// 上游没有这个接口（404/405，或返回了一个普通网页）：改走页面跳转。
		notFound := status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented
		if notFound || (errors.Is(err, errNotJSON) && status == http.StatusOK) {
			form := signed(p.orderParams(c, req, false), c.key)
			html := chutil.AutoSubmitForm(c.apiURL+"submit.php", "POST", "正在跳转到支付页面，如未自动跳转请点击此处", form)
			return &channel.PayResult{Type: channel.ResultHTML, HTML: html}, nil
		}
		if errors.Is(err, errNotJSON) {
			return nil, &chutil.NetError{Err: errors.New("上游返回数据解析失败")}
		}
		return nil, err
	}
	if r.str("code") != "1" {
		return nil, channel.NewError("", "上游下单失败："+chutil.FirstNonEmpty(r.str("msg"), "获取支付接口数据失败"))
	}
	switch {
	case r.str("payurl") != "":
		return &channel.PayResult{Type: channel.ResultJump, URL: r.str("payurl")}, nil
	case r.str("qrcode") != "":
		return &channel.PayResult{Type: channel.ResultQRCode, QRCode: r.str("qrcode")}, nil
	case r.str("urlscheme") != "":
		return &channel.PayResult{Type: channel.ResultURLScheme, URL: r.str("urlscheme")}, nil
	}
	return nil, channel.NewError("", "上游下单失败：未返回支付链接")
}
