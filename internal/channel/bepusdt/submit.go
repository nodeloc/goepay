package bepusdt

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

// Submit 在 BEpusdt 创建交易并返回它的收银台地址：
//
//	web / jump / 未指定 → 跳转到 BEpusdt 收银台（展示收款地址、应付数量与倒计时，PC 与手机通用）
//	scan / jsapi / app / applet → 不支持
//
// 重复下单：BEpusdt 以商户订单号识别同一笔订单。旧交易仍在等待支付且参数没变时原样返回（交易 ID 不变）；
// 已过期 / 已取消时新建一笔（交易 ID 会变，网关随 PayResult.APITradeNo 更新）；已支付或正在确认时返回原交易，
// 这里据此拒绝再次付款。
func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("bepusdt: 下单请求不完整")
	}
	switch req.Method {
	case channel.MethodWeb, channel.MethodJump, "":
	default:
		return nil, channel.ErrNotSupported
	}
	c, err := p.loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	fields, err := p.orderFields(c, req)
	if err != nil {
		return nil, err
	}
	body, err := signedBody(fields, c.token)
	if err != nil {
		return nil, err
	}
	env, err := p.call(ctx, c, "/api/v1/order/create-transaction", body)
	if err != nil {
		return nil, err
	}
	if !env.ok() {
		return nil, channel.NewError("", "BEpusdt 下单失败："+chutil.FirstNonEmpty(env.Message, "未知错误"))
	}
	var t trade
	if err := json.Unmarshal(env.Data, &t); err != nil {
		return nil, &chutil.NetError{Err: errors.New("上游返回数据解析失败")}
	}
	if t.OrderID != "" && string(t.OrderID) != req.Order.TradeNo {
		return nil, errors.New("bepusdt: 上游返回的订单号与本单不一致")
	}
	switch string(t.Status) {
	case statusSuccess:
		return nil, channel.NewError("", "订单已支付，请勿重复付款")
	case statusConfirming:
		return nil, channel.NewError("", "已收到转账，正在等待链上确认，请勿重复付款")
	}
	if t.TradeID == "" {
		return nil, channel.NewError("", "BEpusdt 下单失败：未返回交易 ID")
	}
	u, err := url.Parse(string(t.PaymentURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, channel.NewError("", "BEpusdt 下单失败：返回的收银台地址不合法")
	}
	return &channel.PayResult{Type: channel.ResultJump, URL: string(t.PaymentURL), APITradeNo: string(t.TradeID)}, nil
}

// orderFields 组装创建交易的参数（不含签名）。空值不参与签名，也就不发送。
func (p *Plugin) orderFields(c *config, req *channel.PayRequest) (map[string]any, error) {
	o := req.Order
	switch {
	case o.TradeNo == "":
		return nil, channel.NewError("", "订单号不能为空")
	case o.Amount <= 0:
		return nil, channel.NewError("", "订单金额必须大于 0")
	case req.NotifyURL == "":
		return nil, channel.NewError("", "BEpusdt 支付需要异步通知地址")
	case req.ReturnURL == "":
		return nil, channel.NewError("", "BEpusdt 支付需要同步跳转地址")
	}
	// 协议里金额是 JSON 数字。订单金额是两位小数的定点数，转成最接近的 float64 后，
	// 序列化与签名用的都是它的最短十进制表示（28.88 → 28.88），不会带出浮点误差。
	amount, err := strconv.ParseFloat(o.Amount.String(), 64)
	if err != nil {
		return nil, channel.NewError("", "订单金额不合法")
	}
	fields := map[string]any{
		"order_id":     o.TradeNo,
		"amount":       amount,
		"notify_url":   req.NotifyURL,
		"redirect_url": req.ReturnURL,
		"trade_type":   c.tradeType,
		"fiat":         c.fiat,
		"name":         productName(o),
	}
	if c.rate != "" {
		fields["rate"] = c.rate
	}
	if c.address != "" {
		fields["address"] = c.address
	}
	if t := timeout(c, o, p.deps.Now()); t > 0 {
		fields["timeout"] = t
	}
	return fields, nil
}

// timeout 决定交给 BEpusdt 的订单有效期（秒）；返回 0 表示不传，使用 BEpusdt 的默认值。
//
// 取通道参数与订单剩余有效期中较短的一个，并收进 BEpusdt 接受的范围：不让上游交易比平台订单活得更久
// （平台订单关闭后才到账的转账只能靠事后补单），也不低于它的下限（低于下限的值会被它换成默认值，反而更长）。
func timeout(c *config, o *channel.Order, now time.Time) int64 {
	t := c.timeout
	if !o.ExpireAt.IsZero() {
		left := int64(o.ExpireAt.Sub(now) / time.Second)
		if left < minTimeout {
			left = minTimeout
		}
		if t == 0 || left < t {
			t = left
		}
	}
	if t > maxTimeout {
		t = maxTimeout
	}
	return t
}

// productName 处理商品名：为空时用订单号兜底，过长时截到 60 个字符（BEpusdt 的商品名上限是 64）。
func productName(o *channel.Order) string {
	name := strings.TrimSpace(o.Name)
	if name == "" {
		return o.TradeNo
	}
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	return name
}
